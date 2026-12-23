import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { MAX_ISSUE_ADVANCES, MAX_ISSUE_BLOCKERS } from "@legion/contracts";
import {
  type InfiniteData,
  QueryClient,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { createRoot } from "react-dom/client";
import { MemoryRouter, useLocation } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { holdNotifications } from "../../__tests__/commits";
import { displayTree } from "../../__tests__/display-trees";
import { realClock } from "../../__tests__/fake-clock";
import { nextFrame } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { primarySpec } from "../../api/issue-cache";
import { issueQuery, referenceTargetsQuery, userStateQuery } from "../../api/queries";
import { isLiveQuery, refreshQueries } from "../../api/query-refresh";
import type {
  Actor,
  ArchitectureSource,
  CommentWithTrees,
  DispatchEvent,
  DisplayTree,
  GraphEdge,
  GraphReferences,
  Issue,
  IssueDetails,
  MessageWithTrees,
  Priorities,
  ReferenceTargets,
  UserState,
} from "../../api/types";
import { pageFailedText, pageHeaderControl } from "../../theme/classes";
import { linkText, pageInkText } from "../../theme/shell-classes";
import { AssigneeControl, assigneeControlName } from "../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../issue/DueDateControl";
import { COMPONENT_CHIP, componentsControlName } from "../issue/IssueComponentsLine";
import { labelsControlName } from "../issue/IssueLabels";
import { conversationItemId, eventItemId, pinnedItemMarker, stateForIssue } from "../issue/pins";
import { repoControlName, repoTextControlName } from "../issue/RepoControl";
import { type DocumentBridge, MarginProvider, useMargin } from "../margin/margin-context";
import { issue as marginIssue, specArtifact } from "../margin/margin-fixture";
import {
  addPriorityControlName,
  IssuePriorityLine,
  priorityTriggerName,
  savingPriorityTriggerName,
} from "../priorities/IssuePriorityLine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../shell/keymap";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { blockedByControlName, referencedByControlName } from "./details-names";
import { emptyDetailsReads } from "./details-reads-fixture";
import {
  DETAILS_OPENER_ATTRIBUTE,
  DETAILS_ROW_ATTRIBUTE,
  DETAILS_ROW_REQUEST_EVENT,
  type DetailsRow,
  detailsOpener,
} from "./details-rows";
import { Opener } from "./details-rows-fixture";
import type { IssueField } from "./IssueFieldForms";
import { IssueMarginPanel, PARENT_ERROR_ID, TITLES_READ_FAILED } from "./IssueMargin";
import {
  narrowIssue,
  patchAnswer,
  reviewerClaim,
  sessionClaim,
  settleFocus,
} from "./issue-fixtures";
import {
  DETAILS_ATTRIBUTE,
  FilledMarginSlot,
  type MarginDrawer,
  MarginSlotProvider,
  useMarginDrawerState,
  useMarginSlotFill,
} from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { framesByHand } from "./outline-fixtures";
import { MARGIN_SECTION_NAMES } from "./page-structure";
import {
  ANSWER_LINES,
  BLOCKED_BY_REFUSALS,
  CONTROL_LABELS,
  DUE_DATE_REFUSALS,
  issueStatusWord,
  NODE_TYPE_NAMES,
  STATE_LINES,
} from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";
import { PROPERTY_LABELS } from "./property-labels";
import { FollowingReaderActsProvider } from "./reader-acts";
import { architecture, offPageColours } from "./shared-controls-fixture";
import { PAGE_SIZE, SHOW_MORE, showMoreName } from "./show-more-fixture";
import { DetailsSlot } from "./slots/details";
import { AppProviders, renderAtBrowserEntry } from "./slots/stage-fixtures";
import { firstUsableIn, usableControl } from "./usable-control";
import { blockedByRefusal } from "./useIssueBlockedBy";
import { type IssueHeaderWrites, useIssueHeaderWrites } from "./useIssueHeaderWrites";
import { appClient, focusPastStaleness, restoreWindowFocus } from "./window-focus-fixture";

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

const closedIssue: IssueDetails = { ...issue, closed_at: "2026-09-10T00:00:00Z", status: "done" };

function withNotes(count: number): IssueDetails {
  const notes = Array.from({ length: count }, (_, index) => {
    const slug = `notes-${String(index + 1).padStart(2, "0")}`;
    return {
      ...specArtifact,
      id: slug,
      name: `${slug}.md`,
      primary: false,
      ref_key: `CORE-1/${slug}`,
      slug,
    };
  });
  return { ...issue, artifacts: [specArtifact, ...notes] };
}

const NOTHING_REFERENCES: GraphReferences = {
  edges: [],
  node: graphNode({
    id: "CORE-1",
    issue_key: "CORE-1",
    kind: "issue",
    ref: buildDispatchReference({ key: "CORE-1", kind: "issue" }),
  }),
};

const WAITER_REFERENCES: GraphReferences = {
  ...NOTHING_REFERENCES,
  edges: [waitingEdge("CORE-5", "Ship the release")],
};

const OTHER_WAITER_REFERENCES: GraphReferences = {
  ...NOTHING_REFERENCES,
  edges: [waitingEdge("CORE-6", "Write the notes")],
};

async function readWhatWaits(
  queryClient: QueryClient,
  getReferences: Mock<typeof api.getReferences>,
  answer: GraphReferences | ApiError
): Promise<void> {
  if (answer instanceof ApiError) getReferences.mockRejectedValueOnce(answer);
  else getReferences.mockResolvedValue(answer);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  await act(() =>
    queryClient.refetchQueries({ queryKey: ["references", "to", reference, "blocked_by"] })
  );
}

function readFailure(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "read failed" });
}

function advancesRefusal(): ApiError {
  return new ApiError(409, { code: "ADVANCES_REVISION", error: "the priorities moved meanwhile" });
}

function keysFrom2(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `CORE-${index + 2}`);
}

function filesRow(): HTMLElement {
  const row = screen.getByTestId("issue-files").closest(".grid");
  if (!(row instanceof HTMLElement)) throw new Error("Details draws no Files and documents row");
  return row;
}

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

const SHUT_DRAWER: MarginDrawer = { ...OPEN_DRAWER, open: false };

const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

function detailsQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
}

function renderDetails(
  beside?: (issue: IssueDetails) => ReactNode,
  drawer?: MarginDrawer,
  queryClient = detailsQueryClient()
) {
  const tree = (inDrawer: MarginDrawer | undefined) => (
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <MarginSlotProvider drawer={inDrawer}>
              <FollowingReaderActsProvider>
                <NoTooltips>
                  <CachedIssue>
                    {(details, state) => (
                      <>
                        {beside?.(details)}
                        <Details issue={details} state={state} />
                      </>
                    )}
                  </CachedIssue>
                </NoTooltips>
              </FollowingReaderActsProvider>
            </MarginSlotProvider>
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree(drawer));
  return {
    queryClient,
    redraw: (inDrawer: MarginDrawer) => view.rerender(tree(inDrawer)),
    unmount: view.unmount,
  };
}

function CachedIssue({
  children,
}: {
  children: (issue: IssueDetails, state: UserState | undefined) => ReactNode;
}): ReactNode {
  const details = useQuery(issueQuery("CORE-1")).data;
  const state = useQuery(userStateQuery()).data;
  return details === undefined ? null : children(details, state);
}

function Details({ issue, state }: { issue: IssueDetails; state: UserState | undefined }) {
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  return (
    <IssueMarginPanel
      documentArtifact={primarySpec(issue)}
      editingField={editingField}
      isClosed={issue.closed_at !== null}
      issue={issue}
      onEditingField={setEditingField}
      state={state}
      writes={writes}
    />
  );
}

function stubIssueApi() {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const reads = emptyDetailsReads();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );

  return {
    getIssue,
    getMyState: reads.getMyState,
    patchIssue,
    pinReads: reads.pinReads,
    restore: () => {
      getIssue.mockRestore();
      reads.restore();
      patchIssue.mockRestore();
    },
  };
}

function drawIssue(
  getIssue: Mock<typeof api.getIssue>,
  queryClient: QueryClient,
  details: IssueDetails
): void {
  getIssue.mockResolvedValue(details);
  act(() => {
    queryClient.setQueryData(issueQuery("CORE-1").queryKey, details);
  });
}

function detailsRow(name: string): HTMLElement {
  const row = screen
    .getByText(name, { exact: true, selector: "[data-page-chrome]" })
    .closest(".grid");
  if (!(row instanceof HTMLElement)) throw new Error(`Details draws no ${name} row`);
  return row;
}

test("the Details Priority row shows the inherited P0 and links to its source", async () => {
  const api = stubIssueApi();
  const inherited = {
    ...issue,
    parent: "ACME-1",
    priority: null,
    resolved_priority: 0,
    priority_from: "ACME-1",
  };
  api.getIssue.mockResolvedValue(inherited);
  const { unmount } = renderDetails();
  try {
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.priority));
    expect(row, "Details Priority row").toHaveTextContent("P0 · from ACME-1");
    expect(
      within(row).getByRole("link", { name: "ACME-1" }),
      "Details Priority source"
    ).toHaveAttribute("href", "/issues/ACME-1");
  } finally {
    unmount();
    api.restore();
  }
});

function rowAt(row: DetailsRow): HTMLElement {
  const found = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`Details draws no ${row} row`);
  return found;
}

function blocksReads(getReferences: Mock<typeof api.getReferences>, reference: string): number {
  return getReferences.mock.calls.filter(
    ([to, options]) => to === reference && options?.kind === "blocked_by"
  ).length;
}

function titleReads(titles: Mock<typeof api.getReferenceTargets>, address: string): number {
  return titles.mock.calls.filter(([refs]) => refs.includes(address)).length;
}

function issueNames(
  refs: readonly string[],
  titles: Readonly<Record<string, string>>
): ReferenceTargets {
  return {
    targets: Object.entries(titles).flatMap(([key, name]) => {
      const ref = buildDispatchReference({ key, kind: "issue" });
      return refs.includes(ref) ? [{ gone: false, kind: "issue", name, ref }] : [];
    }),
  };
}

function waitingEdge(key: string, excerpt: string): GraphEdge {
  return {
    created_at: "2026-10-26T00:00:00Z",
    direction: "in",
    excerpt: { text: excerpt },
    kind: "blocked_by",
    node: graphNode({
      id: key,
      issue_key: key,
      kind: "issue",
      ref: buildDispatchReference({ key, kind: "issue" }),
    }),
    source_seq: 4,
  };
}

function waiterUpdated(
  key: string,
  title: string,
  changed: readonly string[],
  seq: number
): DispatchEvent {
  const payload: Record<string, unknown> = {
    ancestors: [],
    assignee: null,
    blocked_by: ["CORE-1"],
    changed,
    closed_at: null,
    key,
    parent: null,
    project: "CORE",
    references_changed: [{ id: "CORE-1", kind: "issue" }],
    status: "todo",
    title,
  };
  return {
    actor: { id: "planner", kind: "session" },
    created_at: "2026-10-26T00:00:00Z",
    id: 12,
    issue_key: key,
    notify: true,
    payload,
    project: "CORE",
    seq,
    type: "issue.updated",
  } as DispatchEvent;
}

function watchEscapes(): { readonly stop: () => void; readonly taken: boolean[] } {
  const taken: boolean[] = [];
  const record = (event: KeyboardEvent) => {
    if (event.key === "Escape") taken.push(event.defaultPrevented);
  };
  window.addEventListener("keydown", record);
  return { stop: () => window.removeEventListener("keydown", record), taken };
}

test("the blocked-by editor stays open on a refusal and says what Dispatch refused", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    )
  );
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    const keys = (await screen.findByLabelText("Issues CORE-1 waits on")) as HTMLInputElement;
    await user.click(keys);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { blocked_by: ["CORE-9"] },
        keyedAttempt
      )
    );
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("There is no issue CORE-9.");
    expect(alert).not.toHaveTextContent("blocked_by");
    expect(within(alert).getByText("CORE-9")).toHaveAttribute("data-author-text");
    expect(
      (screen.getByLabelText("Issues CORE-1 waits on") as HTMLInputElement).value,
      "the refused list is no longer in the box for the reader to mend"
    ).toBe("CORE-9");
    expect(screen.queryByText("Could not update this issue.")).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("a blocked-by save the reader stopped says it may have been saved, and Save sends it anew", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-9");
    jest.useFakeTimers();
    const held = userOnFakeClock();
    await held.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await stopTheLateWrite(queryClient);
    const stoppedLine = screen.getByRole("alert");
    expect(stoppedLine.textContent).toBe(
      stoppedWriteNote("what CORE-1 waits on", "saved", {
        anew: "Saving again sends what the box holds now as a new write.",
      })
    );
    expect(stoppedLine, "the stopped sentence is not marked as the page's words").toHaveAttribute(
      "data-page-chrome"
    );
    expect(stoppedLine, "the stopped sentence is marked as Dispatch's words").not.toHaveAttribute(
      "data-author-text"
    );
    expect(
      (screen.getByLabelText("Issues CORE-1 waits on") as HTMLInputElement).value,
      "the stopped list is no longer in the box"
    ).toBe("CORE-9");

    const stoppedKey = patchIssue.mock.calls[0]?.[2].key;
    const made = patchIssue.mock.calls.length;
    const saved = Promise.withResolvers<Issue>();
    patchIssue.mockImplementation(() => saved.promise);
    await held.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(made + 1));
    expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { blocked_by: ["CORE-9"] }, keyedAttempt);
    expect(
      patchIssue.mock.calls.at(-1)?.[2].key,
      "Save asked the stopped save again under its key"
    ).not.toBe(stoppedKey);
    await act(async () => saved.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-9"] })));
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
  } finally {
    realClock();
    unmount();
    restore();
  }
});

test("a blocked-by save that fails without Dispatch's answer says the page's line in the page's words", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValueOnce(new Error("the page could not build the request"));
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    const failedLine = await screen.findByRole("alert");
    expect(failedLine.textContent).toBe("Could not save what CORE-1 waits on.");
    expect(failedLine, "the page's line is not marked as the page's words").toHaveAttribute(
      "data-page-chrome"
    );
    expect(failedLine, "the page's line is marked as Dispatch's words").not.toHaveAttribute(
      "data-author-text"
    );

    const said = "blocked_by must list issue keys";
    patchIssue.mockRejectedValueOnce(new ApiError(400, { code: "INVALID_INPUT", error: said }));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() => expect(screen.getByRole("alert").textContent).toBe(said));
    expect(
      screen.getByRole("alert"),
      "Dispatch's own words are not marked as Dispatch's"
    ).toHaveAttribute("data-author-text");
    expect(
      screen.getByRole("alert"),
      "Dispatch's own words are marked as the page's"
    ).not.toHaveAttribute("data-page-chrome");
  } finally {
    unmount();
    restore();
  }
});

test("a blocked-by that is set can be changed and cleared from the panel", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-2"] });
  const { unmount } = renderDetails();

  try {
    expect(await screen.findByRole("link", { name: "CORE-2" })).toBeInTheDocument();
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 1) })
    );
    const keys = (await screen.findByLabelText("Issues CORE-1 waits on")) as HTMLInputElement;
    expect(keys.value).toBe("CORE-2");

    await user.clear(keys);
    await user.paste("core-3");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { blocked_by: ["CORE-3"] },
        keyedAttempt
      )
    );
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
    expect(await screen.findByRole("link", { name: "CORE-3" })).toBeInTheDocument();

    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 1) })
    );
    await user.clear(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { blocked_by: [] }, keyedAttempt)
    );
  } finally {
    unmount();
    restore();
  }
});

test("the blocked-by editor refuses Cancel and Escape while the save is out", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const escapes = watchEscapes();
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    const keys = (await screen.findByLabelText("Issues CORE-1 waits on")) as HTMLInputElement;
    await user.click(keys);
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    const cancel = screen.getByRole("button", { name: CONTROL_LABELS.cancel });
    expect(
      cancel,
      "Cancel is drawn as a control while the save it would leave is out"
    ).toHaveAttribute("aria-disabled", "true");
    await user.click(cancel);
    expect(
      screen.getByLabelText("Issues CORE-1 waits on"),
      "Cancel closed the editor over a save whose refusal it would have drawn"
    ).toBeInTheDocument();
    await user.click(keys);
    await user.keyboard("{Escape}");
    expect(
      screen.getByLabelText("Issues CORE-1 waits on"),
      "Escape closed the editor over a save whose refusal it would have drawn"
    ).toBeInTheDocument();
    act(() => cancel.focus());
    await user.keyboard("{Escape}");
    expect(
      screen.getByLabelText("Issues CORE-1 waits on"),
      "Escape on Cancel closed the editor over a save whose refusal it would have drawn"
    ).toBeInTheDocument();
    expect(
      escapes.taken,
      "an Escape the editor held while its save is out went on to the page's keys"
    ).toEqual([true, true]);

    saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-9"] }));
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

test("the blocked-by editor opened again draws no refusal from the attempt before", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    )
  );
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    expect(await screen.findByRole("alert")).toHaveTextContent("There is no issue CORE-9.");
    expect(screen.getByRole("button", { name: CONTROL_LABELS.cancel })).toBeEnabled();
    expect(screen.getByRole("button", { name: CONTROL_LABELS.cancel })).not.toHaveAttribute(
      "aria-disabled",
      "true"
    );

    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.cancel }));
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: blockedByControlName("CORE-1", 0) }));
    expect(await screen.findByLabelText("Issues CORE-1 waits on")).toBeInTheDocument();
    expect(
      screen.queryByRole("alert"),
      "the editor draws the refusal of a save this reader never made"
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("closing Development keeps the blocked-by editor, its typed list and a refusal that lands after the close", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-2 CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { blocked_by: ["CORE-2", "CORE-9"] },
        keyedAttempt
      )
    );

    const development = screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development });
    await user.click(development);
    expect(
      screen.queryByRole("textbox", { name: "Issues CORE-1 waits on" }),
      "a closed Development still shows the blocked-by editor"
    ).toBeNull();
    saving.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    await user.click(development);
    expect(
      screen.queryAllByLabelText("Issues CORE-1 waits on"),
      "closing Development threw away the open blocked-by editor"
    ).toHaveLength(1);
    expect(
      screen.getByLabelText<HTMLInputElement>("Issues CORE-1 waits on").value,
      "closing Development threw away the list typed into the editor"
    ).toBe("CORE-2 CORE-9");
    expect(
      screen.queryByRole("alert")?.textContent,
      "the refusal that landed while Development was closed is drawn nowhere"
    ).toBe("There is no issue CORE-9.");
  } finally {
    unmount();
    restore();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.margin-sections"));
  }
});

test("closing Development hides its rows and keeps the repository box's refused draft for its next open", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();
  const box = () => screen.queryByRole("combobox", { name: repoControlName("CORE-1") });

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    const typed = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await user.click(typed);
    await user.paste("acme");

    const development = screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development });
    await user.click(development);
    expect(development).toHaveAttribute("aria-expanded", "false");
    expect(box(), "a closed Development still shows the repository's box").toBeNull();
    expect(
      screen.queryByRole("button", { name: blockedByControlName("CORE-1", 0) }),
      "a closed Development still shows the Blocked by row's control"
    ).toBeNull();

    await user.click(development);
    expect(
      box(),
      "closing Development threw away the repository's box and its draft"
    ).not.toBeNull();
    expect(box(), "closing Development threw away the name typed into the box").toHaveValue("acme");
    expect(
      box(),
      "closing Development threw away the box's refusal of the name typed into it"
    ).toHaveAttribute("aria-invalid", "true");
  } finally {
    unmount();
    restore();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.margin-sections"));
  }
});

test("Details open with Development closed reads no GitHub link, title or Blocks, and opening Development reads each", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    blocked_by: ["CORE-3"],
    external_links: [
      { kind: "github_pr", url: "https://github.com/acme/web/pull/7" },
      { url: "https://github.com/acme/web/issues/8" },
    ],
  });
  const githubRest = spyOn(api, "githubRest").mockImplementation(
    async () =>
      new Response(JSON.stringify({ state: "open", title: "Ship the web app" }), {
        headers: { "Content-Type": "application/json" },
      })
  );
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const kept = userPreferenceStorageKey("alice", "issue.margin-sections");
  window.localStorage.setItem(kept, "development");
  const { redraw, unmount } = renderDetails(undefined, SHUT_DRAWER);

  try {
    const development = await screen.findByRole("button", {
      name: MARGIN_SECTION_NAMES.development,
    });
    await waitFor(() => expect(development).toHaveAttribute("aria-expanded", "false"));
    redraw(OPEN_DRAWER);
    await act(async () => {});
    expect(
      githubRest,
      "Details read GitHub for the links of a closed Development"
    ).not.toHaveBeenCalled();
    expect(
      titleReads(titles, blocker),
      "Details read the titles of the issues a closed Development's Blocked by waits on"
    ).toBe(0);
    expect(
      blocksReads(getReferences, reference),
      "Details read what waits on the issue for a closed Development"
    ).toBe(0);

    await user.click(development);
    await waitFor(() =>
      expect(
        githubRest.mock.calls.map(([path]) => path).sort(),
        "opening Development did not read each of its links"
      ).toEqual(["repos/acme/web/issues/8", "repos/acme/web/pulls/7"])
    );
    await waitFor(() => {
      expect(
        titleReads(titles, blocker),
        "opening Development did not read the titles of the issues it waits on"
      ).toBeGreaterThan(0);
      expect(
        blocksReads(getReferences, reference),
        "opening Development did not read what waits on the issue"
      ).toBeGreaterThan(0);
    });
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    githubRest.mockRestore();
    restore();
    window.localStorage.removeItem(kept);
  }
});

test("Escape in the blocked-by box closes its editor and goes no further", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const escapes = watchEscapes();
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    const keys = await screen.findByLabelText("Issues CORE-1 waits on");
    await waitFor(() => expect(keys).toHaveFocus());
    await user.keyboard("{Escape}");
    expect(
      screen.queryByLabelText("Issues CORE-1 waits on"),
      "Escape left the blocked-by editor open"
    ).not.toBeInTheDocument();
    expect(
      escapes.taken,
      "Escape in the blocked-by box went on to the page's keys, which close Details on a phone"
    ).toEqual([true]);
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

test("an Escape that ends an IME composition leaves the blocked-by editor open with its list", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const escapes = watchEscapes();
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    const keys = await screen.findByLabelText<HTMLInputElement>("Issues CORE-1 waits on");
    await user.click(keys);
    await user.paste("CORE-2");
    pressAsInputMethod(keys, "Escape", {
      beforePlain: () => {
        expect(
          screen.queryByLabelText("Issues CORE-1 waits on"),
          "an Escape that ended an IME composition closed the blocked-by editor"
        ).toBe(keys);
        expect(
          keys.value,
          "an Escape that ended an IME composition threw the typed list away"
        ).toBe("CORE-2");
      },
    });
    await waitFor(() =>
      expect(
        screen.queryByLabelText("Issues CORE-1 waits on"),
        "Escape left the blocked-by editor open"
      ).not.toBeInTheDocument()
    );
    expect(
      escapes.taken,
      "the editor marked an Escape pressed in a composition taken, or left Safari's or a plain one unmarked"
    ).toEqual([false, true, true]);
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

async function expectEscapeLeavesEditor(
  user: UserEvent,
  { box, control, save }: { box: string; control: string; save: string }
): Promise<void> {
  const escapes = watchEscapes();
  try {
    for (const button of [save, CONTROL_LABELS.cancel]) {
      await user.click(await screen.findByRole("button", { name: control }));
      await waitFor(() => expect(screen.getByLabelText(box)).toHaveFocus());
      const pressed = screen.getByRole("button", { name: button });
      act(() => pressed.focus());
      const before = escapes.taken.length;
      await user.keyboard("{Escape}");
      expect(
        screen.queryByLabelText(box),
        `Escape on the editor's ${button} left the editor open`
      ).not.toBeInTheDocument();
      expect(
        document.activeElement,
        `Escape on the editor's ${button} did not give the focus back to the row's control`
      ).toBe(screen.getByRole("button", { name: control }));
      expect(
        escapes.taken.slice(before).every(Boolean),
        `Escape on the editor's ${button} went on to the page's keys, which close Details`
      ).toBe(true);
    }
  } finally {
    escapes.stop();
  }
}

test("Escape on the parent's Save or Cancel closes its editor alone, with the focus back on Set parent issue", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await expectEscapeLeavesEditor(user, {
      box: PROPERTY_LABELS.parent,
      control: CONTROL_LABELS.set_parent,
      save: CONTROL_LABELS.save_parent,
    });
  } finally {
    unmount();
    restore();
  }
});

test("Escape on the route's Save or Cancel closes its editor alone, with the focus back on the route's control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await expectEscapeLeavesEditor(user, {
      box: PROPERTY_LABELS.route,
      control: "Messages default to no route",
      save: CONTROL_LABELS.save_route,
    });
  } finally {
    unmount();
    restore();
  }
});

test("Escape on the blocked-by Save or Cancel closes its editor alone, with the focus back on its Add", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await expectEscapeLeavesEditor(user, {
      box: "Issues CORE-1 waits on",
      control: blockedByControlName("CORE-1", 0),
      save: CONTROL_LABELS.save_blocked_by,
    });
  } finally {
    unmount();
    restore();
  }
});

test("leaving the blocked-by editor gives the focus back to its Add or Edit", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      document.activeElement,
      "Cancel in the blocked-by editor left the focus on the page"
    ).toBe(screen.getByRole("button", { name: blockedByControlName("CORE-1", 0) }));

    await user.click(screen.getByRole("button", { name: blockedByControlName("CORE-1", 0) }));
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-2");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(
        document.activeElement,
        "a save of the blocked-by list that landed left the focus on the page"
      ).toBe(screen.queryByRole("button", { name: blockedByControlName("CORE-1", 1) }))
    );
  } finally {
    unmount();
    restore();
  }
});

test("on a closed issue, leaving the blocked-by editor hands the focus to the first issue it waits on, else to Development's heading", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await screen.findByLabelText("Issues CORE-1 waits on");
    drawIssue(getIssue, queryClient, closedIssue);
    await user.keyboard("{Escape}");
    expect(
      document.activeElement,
      "Escape in the blocked-by editor of a closed issue that waits on none did not give the focus to Development's heading"
    ).toBe(screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development }));

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3"] });
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 1) })
    );
    await screen.findByLabelText("Issues CORE-1 waits on");
    drawIssue(getIssue, queryClient, { ...closedIssue, blocked_by: ["CORE-3"] });
    await user.keyboard("{Escape}");
    expect(
      document.activeElement,
      "Escape in the blocked-by editor of a closed issue did not give the focus to the first issue it waits on"
    ).toBe(within(detailsRow(PROPERTY_LABELS.blocked_by)).getByRole("link", { name: "CORE-3" }));
  } finally {
    unmount();
    restore();
  }
});

test("a blocked-by save that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, parent: "CORE-2" });
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-3");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(
      screen.getByLabelText("Issues CORE-1 waits on"),
      "the save left the editor's box without the focus"
    ).toHaveFocus();

    const parentLink = await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", {
      name: "CORE-2",
    });
    act(() => parentLink.focus());
    drawIssue(getIssue, queryClient, { ...issue, parent: null });
    await waitFor(() => expect(parentLink).not.toBeInTheDocument());
    expect(document.activeElement, "the parent's link went with the focus elsewhere").toBe(
      document.body
    );

    await act(async () => {
      saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-3"] }));
      await saving.promise;
    });
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the save landing took the focus off the page's body a live update had left it on"
    ).toBe(document.body);
  } finally {
    saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-3"] }));
    unmount();
    restore();
  }
});

test("each refusal of a blocked-by list is the page's sentence about the key it names", () => {
  const refused = (code: string, error: string) => new ApiError(400, { code, error });
  expect(
    blockedByRefusal(refused("BLOCKED_BY_INPUT", "blocked_by issue CORE-9 not found"), "CORE-1", [
      "CORE-2",
      "CORE-9",
    ])
  ).toEqual({ key: "CORE-9", words: "not_found" });
  expect(
    blockedByRefusal(refused("BLOCKED_BY_INPUT", "CORE-1 cannot be blocked by itself"), "CORE-1", [
      "CORE-1",
    ])
  ).toEqual({ key: "CORE-1", words: "itself" });
  const many = keysFrom2(MAX_ISSUE_BLOCKERS + 1);
  expect(
    blockedByRefusal(
      refused("BLOCKED_BY_INPUT", "blocked_by is 1 over the 20-item limit (21/20)"),
      "CORE-1",
      many
    )
  ).toEqual({ words: "too_many" });
  expect(
    blockedByRefusal(new ApiError(500, { code: "INTERNAL", error: "boom" }), "CORE-1", ["CORE-2"])
  ).toBeUndefined();
});

test("a blocked-by list that would make a loop is the page's sentence about the issue it names", () => {
  const refused = (error: string) => new ApiError(409, { code: "DEPENDENCY_CYCLE", error });
  expect(
    blockedByRefusal(
      refused("CORE-1 would wait on itself through blocked_by and parent links"),
      "CORE-1",
      ["CORE-7"]
    )
  ).toEqual({ key: "CORE-1", words: "cycle" });
  expect(
    blockedByRefusal(refused("the dependency graph is deeper than 64 links"), "CORE-1", ["CORE-7"])
  ).toEqual({ words: "too_deep" });

  const sentences = Object.values(BLOCKED_BY_REFUSALS).map(
    ({ after, before }) => `${before}KEY${after}`
  );
  expect(sentences).toEqual([
    "KEY would then wait on itself, through the issues it waits on, its parent or its children.",
    "KEY is this issue, and an issue cannot wait on itself.",
    "There is no issue KEY.",
    "These issues wait on one another through more links than Dispatch follows, so it cannot check them for a loop.KEY",
    `An issue can wait on at most ${MAX_ISSUE_BLOCKERS} issues.KEY`,
  ]);
  for (const sentence of sentences) {
    expect(sentence).not.toMatch(/blocked_by|_/u);
  }
});

test("Blocked by draws every issue this one waits on whole, with no Show more", async () => {
  const { getIssue, restore } = stubIssueApi();
  const blockers = keysFrom2(MAX_ISSUE_BLOCKERS);
  getIssue.mockResolvedValue({ ...issue, blocked_by: blockers });
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("link", { name: "CORE-2" });
    const row = detailsRow(PROPERTY_LABELS.blocked_by);
    expect(
      within(row)
        .getAllByRole("link")
        .map((link) => link.textContent),
      "the Blocked by row does not draw every issue this one waits on"
    ).toEqual(blockers);
    expect(
      within(row).queryByRole("button", { name: SHOW_MORE }),
      "the Blocked by row offers to show a list it already draws whole"
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("Details' Blocks is read again when another issue starts waiting on this one", async () => {
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const node = graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference });
  let edges: GraphReferences["edges"] = [];
  const getReferences = spyOn(api, "getReferences").mockImplementation(async () => ({
    edges,
    node,
  }));
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-5": "Ship the release" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() => expect(blocksReads(getReferences, reference)).toBe(1));
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent(CONTROL_LABELS.none)
    );

    edges = [waitingEdge("CORE-5", "Ship the release")];
    refreshQueries(
      queryClient,
      eventRefreshTargets(waiterUpdated("CORE-5", "Ship the release", ["blocked_by"], 4), "alice")
    );

    await waitFor(() =>
      expect(
        blocksReads(getReferences, reference),
        "Blocks was not read again on CORE-5's event"
      ).toBe(2)
    );
    const row = detailsRow(PROPERTY_LABELS.blocks);
    expect(
      await within(row).findByRole("link", { name: "CORE-5" }),
      "Blocks does not draw the issue that started waiting on CORE-1"
    ).toHaveAttribute("href", "/issues/CORE-5");
    await waitFor(() => expect(row).toHaveTextContent("Ship the release"));
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Details' Blocks draws the new title of an issue that waits on this one once it is renamed", async () => {
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  let title = "Ship the release";
  const getReferences = spyOn(api, "getReferences").mockImplementation(async () => ({
    edges: [waitingEdge("CORE-5", title)],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  }));
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-5": title })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.blocks));
    await within(row).findByRole("link", { name: "CORE-5" });
    await waitFor(() => expect(row).toHaveTextContent("Ship the release"));

    title = "Ship the second release";
    refreshQueries(
      queryClient,
      eventRefreshTargets(waiterUpdated("CORE-5", title, ["title"], 5), "alice")
    );

    await waitFor(() =>
      expect(row, "Blocks keeps the old title of CORE-5 after its rename").toHaveTextContent(
        "Ship the second release"
      )
    );
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Details' Blocks keeps the titles it drew while the names read of a changed set is out, until that read fails", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const waiter = buildDispatchReference({ key: "CORE-5", kind: "issue" });
  const newcomer = buildDispatchReference({ key: "CORE-6", kind: "issue" });
  let edges: GraphReferences["edges"] = [waitingEdge("CORE-5", "Ship the release")];
  const getReferences = spyOn(api, "getReferences").mockImplementation(async () => ({
    edges,
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  }));
  const held = Promise.withResolvers<ReferenceTargets>();
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    refs.includes(newcomer) ? held.promise : issueNames(refs, { "CORE-5": "Ship the release" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release")
    );

    edges = [...edges, waitingEdge("CORE-6", "Write the notes")];
    refreshQueries(
      queryClient,
      eventRefreshTargets(waiterUpdated("CORE-6", "Write the notes", ["blocked_by"], 4), "alice")
    );
    await blocksRow().findByRole("link", { name: "CORE-6" });
    await waitFor(() => expect(titleReads(titles, newcomer)).toBe(1));
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks drew CORE-5 by its key alone while the names read of the new set is out"
    ).toHaveTextContent("Ship the release");

    await act(async () =>
      held.reject(new ApiError(500, { code: "INTERNAL", error: "read failed" }))
    );
    const retry = await blocksRow().findByRole("button", { name: CONTROL_LABELS.retry });
    expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED);
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks drew a title its failed read holds no answer for"
    ).not.toHaveTextContent("Ship the release");

    const retried = Promise.withResolvers<ReferenceTargets>();
    titles.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titleReads(titles, newcomer)).toBe(2));
    expect(
      retry,
      "the line and its Retry went while the read Retry sent is out"
    ).toBeInTheDocument();
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks drew the titles of the set before while the read Retry sent is out"
    ).not.toHaveTextContent("Ship the release");

    await act(async () =>
      retried.resolve(
        issueNames([waiter, newcomer], {
          "CORE-5": "Ship the release",
          "CORE-6": "Write the notes",
        })
      )
    );
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Write the notes")
    );
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocked by keeps the titles it drew while the names read of a changed list is out", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const added = buildDispatchReference({ key: "CORE-4", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const held = Promise.withResolvers<ReferenceTargets>();
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    refs.includes(added) ? held.promise : issueNames(refs, { "CORE-3": "Fix the build" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3", "CORE-4"] });
    await blockedBy().findByRole("link", { name: "CORE-4" });
    await waitFor(() => expect(titleReads(titles, added)).toBe(1));
    expect(
      detailsRow(PROPERTY_LABELS.blocked_by),
      "Blocked by drew CORE-3 by its key alone while the names read of the new list is out"
    ).toHaveTextContent("Fix the build");

    await act(async () =>
      held.resolve(
        issueNames([blocker, added], { "CORE-3": "Fix the build", "CORE-4": "Pin the toolchain" })
      )
    );
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Pin the toolchain")
    );
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Details' Blocks says nothing while its read is out, and None once it answers with none", async () => {
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const answer = Promise.withResolvers<GraphReferences>();
  const getReferences = spyOn(api, "getReferences").mockImplementation(() => answer.promise);
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() =>
      expect(getReferences).toHaveBeenCalledWith(reference, { kind: "blocked_by" })
    );
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks reads None while its read is out"
    ).not.toHaveTextContent(CONTROL_LABELS.none);

    answer.resolve({
      edges: [],
      node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    });
    await waitFor(() =>
      expect(
        detailsRow(PROPERTY_LABELS.blocks),
        "Blocks does not read None for an answer that holds nothing waiting on the issue"
      ).toHaveTextContent(CONTROL_LABELS.none)
    );
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("a refresh that fails over an answer a row of Details holds keeps that answer drawn and says no failure", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(WAITER_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-3": "Fix the build", "CORE-5": "Ship the release" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() => {
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build");
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release");
    });

    titles.mockRejectedValue(readFailure());
    await act(() => queryClient.refetchQueries({ queryKey: ["reference-targets"] }));
    await readWhatWaits(queryClient, getReferences, readFailure());
    const refreshed = [
      referenceTargetsQuery([buildDispatchReference({ key: "CORE-3", kind: "issue" })]).queryKey,
      referenceTargetsQuery([buildDispatchReference({ key: "CORE-5", kind: "issue" })]).queryKey,
      ["references", "to", reference, "blocked_by"],
    ].map((queryKey) => queryClient.getQueryState(queryKey));
    expect(
      refreshed.map((state) => [state?.status, state?.data !== undefined]),
      "a read of the panel was not refreshed with a failure over the answer it holds"
    ).toEqual([
      ["error", true],
      ["error", true],
      ["error", true],
    ]);

    for (const label of [PROPERTY_LABELS.blocked_by, PROPERTY_LABELS.blocks]) {
      const row = within(detailsRow(label));
      expect(
        row.queryByRole("alert"),
        `${label} says a failure over the answer it holds`
      ).toBeNull();
      expect(
        row.queryByRole("button", { name: CONTROL_LABELS.retry }),
        `${label} offers a Retry of a read that holds its answer`
      ).toBeNull();
    }
    expect(
      detailsRow(PROPERTY_LABELS.blocked_by),
      "Blocked by took away the titles its failed refresh left it"
    ).toHaveTextContent("Fix the build");
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks took away the titles its failed refresh left it"
    ).toHaveTextContent("Ship the release");
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("a read that fails again in the same words is said again, while Retry keeps the focus", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const retried = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(1));
    const failed = await blockedBy().findByRole("alert");
    const retry = blockedBy().getByRole("button", { name: CONTROL_LABELS.retry });

    titles.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    await act(async () =>
      retried.reject(new ApiError(500, { code: "INTERNAL", error: "read failed" }))
    );
    await waitFor(() =>
      expect(retry, "Retry still reads busy after the read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );

    const failedAgain = blockedBy().getByRole("alert");
    expect(failedAgain).toHaveTextContent(TITLES_READ_FAILED);
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);
  } finally {
    stopBlurring();
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("a read that failed on its first load keeps its Retry, with the focus, while the read is out, and hands the focus on in its row once it answers", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const getReferences = spyOn(api, "getReferences").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const titlesRetry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const titlesHeld = Promise.withResolvers<ReferenceTargets>();
    titles.mockImplementationOnce(() => titlesHeld.promise);
    act(() => titlesRetry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(
        titlesRetry,
        "the line and its Retry went while the titles Retry read again are out"
      ).toBeInTheDocument();
      expect(
        titlesRetry,
        "Retry does not read busy while the titles it read again are out"
      ).toHaveAttribute("aria-busy", "true");
    });
    expect(
      document.activeElement,
      "Retry lost the focus while the titles it read again are out"
    ).toBe(titlesRetry);
    await act(async () => titlesHeld.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    expect(
      document.activeElement,
      "the titles answered, and the focus fell to the page rather than to the row's control"
    ).toBe(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));

    const blocksRetry = await blocksRow().findByRole("button", { name: CONTROL_LABELS.retry });
    const blocksHeld = Promise.withResolvers<GraphReferences>();
    getReferences.mockImplementationOnce(() => blocksHeld.promise);
    act(() => blocksRetry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(getReferences).toHaveBeenCalledTimes(2));
    await waitFor(() => {
      expect(
        blocksRetry,
        "the line and its Retry went while the read Retry sent again is out"
      ).toBeInTheDocument();
      expect(
        blocksRetry,
        "Retry does not read busy while the read it sent again is out"
      ).toHaveAttribute("aria-busy", "true");
    });
    expect(document.activeElement, "Retry lost the focus while the read it sent again is out").toBe(
      blocksRetry
    );
    await act(async () =>
      blocksHeld.resolve({
        edges: [waitingEdge("CORE-5", "Ship the release")],
        node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
      })
    );
    const waiting = await blocksRow().findByRole("link", { name: "CORE-5" });
    expect(
      document.activeElement,
      "Blocks answered, and the focus fell to the page rather than to the first issue it drew"
    ).toBe(waiting);
  } finally {
    stopBlurring();
    unmount();
    getReferences.mockRestore();
    titles.mockRestore();
    restore();
  }
});

test("Blocks hands the focus of its Retry to its None when the read answers with none", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences")
    .mockResolvedValue({
      edges: [],
      node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    })
    .mockRejectedValueOnce(new ApiError(500, { code: "INTERNAL", error: "read failed" }));
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    const none = await blocksRow().findByText(CONTROL_LABELS.none);
    expect(
      document.activeElement,
      "Blocks answered with none, and the focus fell to the page rather than to its None"
    ).toBe(none);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocks says the titles it could not read, and its Retry draws them and hands the focus to the first issue", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const waiter = buildDispatchReference({ key: "CORE-5", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [waitingEdge("CORE-5", "Ship the release")],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED);
    expect(
      blocksRow().getByRole("link", { name: "CORE-5" }),
      "Blocks drew no issue whose title it could not read"
    ).toHaveAttribute("href", "/issues/CORE-5");
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks drew a title it could not read"
    ).not.toHaveTextContent("Ship the release");

    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titleReads(titles, waiter)).toBe(2));
    await act(async () => answered.resolve(issueNames([waiter], { "CORE-5": "Ship the release" })));
    await waitFor(() =>
      expect(
        blocksRow().queryByRole("alert"),
        "the titles answered, but Blocks still says they failed"
      ).toBeNull()
    );
    expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release");
    expect(
      document.activeElement,
      "the titles answered, and the focus fell to the page rather than to the first issue Blocks draws"
    ).toBe(blocksRow().getByRole("link", { name: "CORE-5" }));
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocks says a read that fails again in the same words again, while its Retry keeps the focus", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences")
    .mockResolvedValue({
      edges: [],
      node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    })
    .mockRejectedValueOnce(new ApiError(500, { code: "INTERNAL", error: "read failed" }));
  const retried = Promise.withResolvers<GraphReferences>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const failed = blocksRow().getByRole("alert");

    getReferences.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    await act(async () =>
      retried.reject(new ApiError(500, { code: "INTERNAL", error: "read failed" }))
    );
    await waitFor(() =>
      expect(retry, "Retry still reads busy after the read failed again").not.toHaveAttribute(
        "aria-busy"
      )
    );

    const failedAgain = blocksRow().getByRole("alert");
    expect(failedAgain).toHaveTextContent("Could not read what this issue blocks.");
    expect(
      failedAgain,
      "the second failure was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(failed);
    expect(
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);
  } finally {
    stopBlurring();
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocks read again on an event, not by its Retry, leaves the focus its Retry held on the page's body", async () => {
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences")
    .mockResolvedValue({
      edges: [waitingEdge("CORE-5", "Ship the release")],
      node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    })
    .mockRejectedValueOnce(new ApiError(500, { code: "INTERNAL", error: "read failed" }));
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    act(() => retry.focus());
    await act(() =>
      queryClient.refetchQueries({ queryKey: ["references", "to", reference, "blocked_by"] })
    );
    await blocksRow().findByRole("link", { name: "CORE-5" });
    expect(retry, "Blocks answered, but its Retry is still drawn").not.toBeInTheDocument();
    await settleFocus();
    expect(
      document.activeElement,
      "Blocks answered on an event, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("a failed refresh of what waits on the issue keeps Blocks' list, and the titles' Retry with its focus", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(WAITER_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED);
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await readWhatWaits(queryClient, getReferences, readFailure());
    expect(
      queryClient.getQueryState(["references", "to", reference, "blocked_by"])?.status,
      "what waits on the issue was not read again with a failure"
    ).toBe("error");
    expect(
      blocksRow().queryByText("Could not read what this issue blocks."),
      "Blocks says a failure over the list it holds"
    ).toBeNull();
    expect(
      blocksRow().queryByRole("link", { name: "CORE-5" }),
      "Blocks took away the list a failed refresh left it"
    ).not.toBeNull();
    expect(
      retry,
      "the titles' Retry went with a refresh that failed over Blocks' list"
    ).toBeInTheDocument();
    expect(
      retry,
      "the titles' Retry stopped reading busy as a refresh failed over Blocks' list, though its own read is still out"
    ).toHaveAttribute("aria-busy", "true");
    await settleFocus();
    expect(
      document.activeElement,
      "the titles' Retry lost the focus as what waits on the issue failed again"
    ).toBe(retry);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("while the Blocked by editor is open, the titles' Retry hands its focus to the first issue the row waits on", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    await user.click(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
    await blockedBy().findByRole("textbox", { name: "Issues CORE-1 waits on" });

    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    expect(
      document.activeElement,
      "the titles answered with the editor open, and the focus went elsewhere than the first issue the row waits on"
    ).toBe(blockedBy().getByRole("link", { name: "CORE-3" }));
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("on a closed issue, the titles' Retry hands its focus to the first issue the row waits on", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...closedIssue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    expect(
      blockedBy().queryByRole("button", { name: blockedByControlName("CORE-1", 1) }),
      "a closed issue's Blocked by draws its control"
    ).toBeNull();

    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await act(async () => answered.resolve({ targets: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    expect(
      document.activeElement,
      "the titles answered on a closed issue, and the focus fell to the page rather than to the first issue the row waits on"
    ).toBe(blockedBy().getByRole("link", { name: "CORE-3" }));
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry whose answer reaches the page with a refresh that failed over it hands its focus to the row's control", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const titlesKey = referenceTargetsQuery([blocker]).queryKey;
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    titles.mockImplementationOnce(() => answered.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titleReads(titles, blocker)).toBe(2));

    const held = holdNotifications();
    try {
      answered.resolve(issueNames([blocker], { "CORE-3": "Fix the build" }));
      await waitFor(() => expect(queryClient.getQueryState(titlesKey)?.status).toBe("success"));
      titles.mockRejectedValueOnce(readFailure());
      await queryClient.refetchQueries({ exact: true, queryKey: titlesKey });
    } finally {
      held.tell();
    }
    const titlesRead = queryClient.getQueryState(titlesKey);
    expect(
      [titlesRead?.status, titlesRead?.errorUpdateCount, titlesRead?.data !== undefined],
      "the refresh did not fail over the titles' answer"
    ).toEqual(["error", 2, true]);
    expect(
      blockedBy().queryByRole("alert"),
      "Blocked by says a failure over the titles it holds"
    ).toBeNull();
    expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build");
    expect(
      document.activeElement,
      "the titles answered the press, and the focus fell to the page rather than to the row's control"
    ).toBe(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("while the Blocked by editor is open, a write elsewhere that leaves the issue waiting on nothing leaves the titles' Retry's focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(
    new ApiError(500, { code: "INTERNAL", error: "read failed" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    await user.click(blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
    await blockedBy().findByRole("textbox", { name: "Issues CORE-1 waits on" });
    act(() => retry.focus());

    const read = queryClient.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey);
    if (read === undefined) throw new Error("Details reads no cached issue");
    act(() => queryClient.setQueryData(issueQuery("CORE-1").queryKey, { ...read, blocked_by: [] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the issue waits on nothing, but Blocked by still says its titles failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the issue waits on nothing with the editor open, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry whose read failed again leaves its focus on the page's body when the titles answer later on an event", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const titles = spyOn(api, "getReferenceTargets")
    .mockRejectedValueOnce(new ApiError(500, { code: "INTERNAL", error: "read failed" }))
    .mockRejectedValueOnce(new ApiError(500, { code: "INTERNAL", error: "read failed" }));
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    const failed = blockedBy().getByRole("alert");
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        blockedBy().getByRole("alert"),
        "the titles failed again, said in the same line"
      ).not.toBe(failed)
    );
    expect(document.activeElement, "Retry lost the focus when its read failed again").toBe(retry);

    await act(() => queryClient.refetchQueries({ queryKey: ["reference-targets"] }));
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the titles answered, but Blocked by still says they failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered on an event after Retry's read failed, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry taken away by blockers changed elsewhere while its read is out leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    const retry = await waitFor(() =>
      blockedBy().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-4"] });
    await blockedBy().findByRole("link", { name: "CORE-4" });
    await waitFor(() =>
      expect(
        blockedBy().queryByRole("alert"),
        "the issue waits on another set, but Blocked by still says the titles of the old one failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the blockers changed elsewhere while the titles' read was out, and the focus left the page's body though that read had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry taken away by blockers changed back elsewhere to a set already read leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-3": "Fix the build" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    titles.mockRejectedValueOnce(readFailure());
    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-4"] });
    const retry = await blockedBy().findByRole("button", { name: CONTROL_LABELS.retry });
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3"] });
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    expect(
      blockedBy().queryByRole("alert"),
      "the issue waits on the set read before, but Blocked by still says the titles of the other failed"
    ).toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "the blockers changed back elsewhere while the titles' read was out, and the focus left the page's body though that read had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry taken away by blockers changed back elsewhere to a set whose read failed and then answered leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"] });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets")
    .mockImplementation(async (refs) => issueNames(refs, { "CORE-3": "Fix the build" }))
    .mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    await waitFor(() =>
      expect(blockedBy().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED)
    );
    await act(() => queryClient.refetchQueries({ queryKey: ["reference-targets"] }));
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    titles.mockRejectedValueOnce(readFailure());
    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-4"] });
    const retry = await blockedBy().findByRole("button", { name: CONTROL_LABELS.retry });
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3"] });
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    expect(
      blockedBy().queryByRole("alert"),
      "the issue waits on the set read before, but Blocked by still says the titles of the other failed"
    ).toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "the blockers changed back elsewhere to a set whose read failed and then answered before the press, and the focus left the page's body though the read the press was for had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("the titles' Retry whose read failed while its blockers changed elsewhere, and was dropped from the cache before they changed back, leaves its focus on the page's body", async () => {
  const details = titlesRetryDetails();

  try {
    const retry = await details.press();
    details.drawBlockers(["CORE-4"]);
    await details.blockedBy().findByRole("link", { name: "CORE-4" });
    expect(
      retry,
      "the issue waits on a set whose titles failed too, but the titles' Retry went"
    ).toBeInTheDocument();
    expect(document.activeElement, "the titles' Retry lost the focus as the set changed").toBe(
      retry
    );

    await act(async () => details.failPress());
    await waitFor(() =>
      expect(
        details.queryClient.getQueryState(details.pressedFor)?.fetchStatus,
        "the read the press sent did not end"
      ).toBe("idle")
    );
    act(() => details.queryClient.removeQueries({ exact: true, queryKey: details.pressedFor }));
    details.drawBlockers(["CORE-3"]);
    await waitFor(() =>
      expect(
        retry,
        "the set pressed for came back unread, but the titles' Retry is still drawn"
      ).not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the set pressed for came back after its read failed under another, and the focus left the page's body though no read answered the press"
    ).toBe(document.body);
  } finally {
    details.restore();
  }
});

test("the titles' Retry whose blockers changed elsewhere and back while its read is out hands its focus to the row's control once that read answers", async () => {
  const details = titlesRetryDetails();

  try {
    const retry = await details.press();
    details.drawBlockers(["CORE-4"]);
    await details.blockedBy().findByRole("link", { name: "CORE-4" });
    details.drawBlockers(["CORE-3"]);
    await details.blockedBy().findByRole("link", { name: "CORE-3" });
    expect(
      retry,
      "the issue waits again on the set pressed for, whose read is still out, but the titles' Retry went"
    ).toBeInTheDocument();
    expect(
      document.activeElement,
      "the titles' Retry lost the focus as the set changed and back"
    ).toBe(retry);

    await act(async () => details.answerPress());
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    expect(retry, "the titles answered, but their Retry is still drawn").not.toBeInTheDocument();
    expect(
      document.activeElement,
      "the read the press sent answered after the set changed elsewhere and back, and the focus fell to the page rather than to the row's control"
    ).toBe(details.blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
  } finally {
    details.restore();
  }
});

test("the titles' Retry whose blockers changed elsewhere to a set whose read failed again, and back, while its read is out hands its focus to the row's control once that read answers", async () => {
  const details = titlesRetryDetails();

  try {
    const retry = await details.press();
    details.titles.mockRejectedValueOnce(readFailure());
    details.drawBlockers(["CORE-4"]);
    await waitFor(() =>
      expect(
        details.queryClient.getQueryState(details.otherSet)?.errorUpdateCount,
        "the other set's titles were not read again with a failure"
      ).toBe(2)
    );
    details.drawBlockers(["CORE-3"]);
    await details.blockedBy().findByRole("link", { name: "CORE-3" });
    expect(
      retry,
      "the issue waits again on the set pressed for, whose read is still out, but the titles' Retry went"
    ).toBeInTheDocument();
    expect(
      document.activeElement,
      "the titles' Retry lost the focus as the set changed and back"
    ).toBe(retry);

    await act(async () => details.answerPress());
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Fix the build")
    );
    expect(retry, "the titles answered, but their Retry is still drawn").not.toBeInTheDocument();
    expect(
      document.activeElement,
      "the read the press sent answered after the set changed to one whose read failed again and back, and the focus fell to the page rather than to the row's control"
    ).toBe(details.blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
  } finally {
    details.restore();
  }
});

test("the titles' Retry pressed again under another set hands its focus to the row's control once that press's read answers, though the first press's read failed meanwhile", async () => {
  const details = titlesRetryDetails();
  const otherRead = Promise.withResolvers<ReferenceTargets>();

  try {
    const retry = await details.press();
    details.titles.mockImplementationOnce(() => otherRead.promise);
    details.drawBlockers(["CORE-4"]);
    await details.blockedBy().findByRole("link", { name: "CORE-4" });
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
    expect(document.activeElement, "the titles' Retry lost the focus as the set changed").toBe(
      retry
    );
    await details.user.keyboard("{Enter}");

    details.drawBlockers(["CORE-3"]);
    await details.blockedBy().findByRole("link", { name: "CORE-3" });
    await act(async () => details.failPress());
    await waitFor(() =>
      expect(
        details.queryClient.getQueryState(details.pressedFor)?.errorUpdateCount,
        "the first press's read did not fail"
      ).toBe(2)
    );
    details.drawBlockers(["CORE-4"]);
    await details.blockedBy().findByRole("link", { name: "CORE-4" });
    expect(
      retry,
      "the issue waits again on the set of the second press, whose read is still out, but the titles' Retry went"
    ).toBeInTheDocument();
    expect(
      document.activeElement,
      "the titles' Retry lost the focus as the set changed and back"
    ).toBe(retry);

    await act(async () =>
      otherRead.resolve(issueNames([details.otherBlocker], { "CORE-4": "Ship the release" }))
    );
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocked_by)).toHaveTextContent("Ship the release")
    );
    expect(retry, "the titles answered, but their Retry is still drawn").not.toBeInTheDocument();
    expect(
      document.activeElement,
      "the read the second press joined answered after the first press's read failed, and the focus fell to the page rather than to the row's control"
    ).toBe(details.blockedBy().getByRole("button", { name: blockedByControlName("CORE-1", 1) }));
  } finally {
    details.restore();
  }
});

test("Blocks' titles Retry taken away by what waits on the issue changed elsewhere while its read is out leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(WAITER_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() =>
      blocksRow().getByRole("button", { name: CONTROL_LABELS.retry })
    );
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await readWhatWaits(queryClient, getReferences, OTHER_WAITER_REFERENCES);
    await blocksRow().findByRole("link", { name: "CORE-6" });
    await waitFor(() =>
      expect(
        blocksRow().queryByRole("alert"),
        "other issues wait on this one, but Blocks still says the titles of the old ones failed"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "what waits on the issue changed elsewhere while the titles' read was out, and the focus left the page's body though that read had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocks' titles Retry taken away by what waits on the issue changed back elsewhere to a set already read leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(WAITER_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-5": "Ship the release" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release")
    );
    titles.mockRejectedValueOnce(readFailure());
    await readWhatWaits(queryClient, getReferences, OTHER_WAITER_REFERENCES);
    const retry = await blocksRow().findByRole("button", { name: CONTROL_LABELS.retry });
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await readWhatWaits(queryClient, getReferences, WAITER_REFERENCES);
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release")
    );
    expect(
      blocksRow().queryByRole("alert"),
      "the set read before waits on the issue again, but Blocks still says the titles of the other failed"
    ).toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "what waits on the issue changed back elsewhere while the titles' read was out, and the focus left the page's body though that read had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

test("Blocks' titles Retry taken away by what waits on the issue changed back elsewhere to a set whose read failed and then answered leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(WAITER_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets")
    .mockImplementation(async (refs) => issueNames(refs, { "CORE-5": "Ship the release" }))
    .mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    await waitFor(() =>
      expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED)
    );
    await act(() => queryClient.refetchQueries({ queryKey: ["reference-targets"] }));
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release")
    );
    titles.mockRejectedValueOnce(readFailure());
    await readWhatWaits(queryClient, getReferences, OTHER_WAITER_REFERENCES);
    const retry = await blocksRow().findByRole("button", { name: CONTROL_LABELS.retry });
    titles.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));

    await readWhatWaits(queryClient, getReferences, WAITER_REFERENCES);
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent("Ship the release")
    );
    expect(
      blocksRow().queryByRole("alert"),
      "the set read before waits on the issue again, but Blocks still says the titles of the other failed"
    ).toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "what waits on the issue changed back elsewhere to a set whose read failed and then answered before the press, and the focus left the page's body though the read the press was for had not answered"
    ).toBe(document.body);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
  }
});

const MANY = 2 * PAGE_SIZE + 5;

function numbered(stem: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) => `${stem}${String(index + 1).padStart(2, "0")}`
  );
}

const MANY_ENTRIES: IssueDetails = {
  ...withNotes(MANY - 1),
  components: {
    ids: numbered("panel-", 25),
    inherited_from: null,
    mode: "explicit",
    reason: null,
    unknown: numbered("retired-", MANY - 25),
  },
  external_links: [
    ...numbered("", MANY).map((number) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/web/pull/${number}`,
    })),
    ...numbered("", MANY).map((number) => ({
      url: `https://github.com/acme/web/issues/${number}`,
    })),
  ],
};

const MANY_PINS = [
  ...numbered("00000000-0000-4000-8000-0000000000", PAGE_SIZE + 5).map((id) =>
    conversationItemId("comment", id)
  ),
  ...Array.from({ length: MANY - PAGE_SIZE - 5 }, (_, index) => eventItemId({ id: 900 + index })),
];

function stubManyEntries(): () => void {
  const { getIssue, getMyState, restore } = stubIssueApi();
  getIssue.mockResolvedValue(MANY_ENTRIES);
  getMyState.mockResolvedValue(pinnedState(...MANY_PINS));
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const stubs = [
    spyOn(api, "getReferences").mockResolvedValue({
      edges: keysFrom2(MANY).map((key) => waitingEdge(key, `Waits for ${key}`)),
      node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
    }),
    spyOn(api, "githubRest").mockImplementation(
      async () =>
        new Response(JSON.stringify({ state: "open", title: "Ship the web app" }), {
          headers: { "Content-Type": "application/json" },
        })
    ),
    spyOn(api, "getArchitecture").mockResolvedValue(architecture),
  ];
  return () => {
    for (const stub of stubs) stub.mockRestore();
    restore();
  };
}

function drawnChips(testId: string): HTMLElement[] {
  return [...screen.getByTestId(testId).querySelectorAll<HTMLElement>(COMPONENT_CHIP)].filter(
    (chip) => !chip.hidden
  );
}

interface PagedList {
  readonly box: () => HTMLElement;
  readonly entries: () => readonly Element[];
}

function linksOfRow(name: string): PagedList {
  return {
    box: () => detailsRow(name),
    entries: () => within(detailsRow(name)).getAllByRole("link"),
  };
}

const PAGED_LISTS: readonly (readonly [string, PagedList])[] = [
  ["Blocks", linksOfRow(PROPERTY_LABELS.blocks)],
  ["Pull request", linksOfRow(PROPERTY_LABELS.pull_request)],
  ["Links", linksOfRow(PROPERTY_LABELS.external_links)],
  [
    "Components, the retired ones after the live ones",
    {
      box: () => detailsRow(PROPERTY_LABELS.components),
      entries: () => drawnChips("issue-components"),
    },
  ],
  [
    "Files and documents",
    {
      box: () => filesRow(),
      entries: () => within(screen.getByTestId("issue-files")).getAllByRole("listitem"),
    },
  ],
  [
    "Pinned, the history's lines after the comments",
    {
      box: () => screen.getByRole("region", { name: CONTROL_LABELS.pinned }),
      entries: () =>
        within(screen.getByRole("region", { name: CONTROL_LABELS.pinned })).getAllByRole(
          "listitem"
        ),
    },
  ],
];

test.each(PAGED_LISTS)(
  "%s: 20 entries at a time under Show more, which says how many are left, moves the focus to the first entry it drew and goes at the end",
  async (_name, list) => {
    const user = userEvent.setup();
    const restoreReads = stubManyEntries();
    const { unmount } = renderDetails(undefined, OPEN_DRAWER);

    try {
      await waitFor(() =>
        expect(list.entries(), "the list does not draw its first 20 entries").toHaveLength(
          PAGE_SIZE
        )
      );
      const more = within(list.box()).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(MANY - PAGE_SIZE));

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries(), "Show more did not draw the next 20 entries").toHaveLength(
        2 * PAGE_SIZE
      );
      expect(more.textContent).toBe(showMoreName(MANY - 2 * PAGE_SIZE));
      expect(
        list.entries()[PAGE_SIZE]?.contains(document.activeElement),
        "Show more did not move the focus to the first entry it drew"
      ).toBe(true);

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries()).toHaveLength(MANY);
      expect(more.isConnected, "Show more stayed once every entry was drawn").toBe(false);
      expect(
        list.entries()[2 * PAGE_SIZE]?.contains(document.activeElement),
        "Show more went with the last entries and did not move the focus to the first it drew"
      ).toBe(true);
    } finally {
      unmount();
      restoreReads();
    }
  }
);

test("Referenced by's control is in the page's ink, opens the list and reads the count", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const toggle = await screen.findByRole("button", { name: referencedByControlName(undefined) });
    expect(toggle, "Referenced by's control is not in the page's ink").toHaveClass(pageInkText);
    for (const token of linkText.split(" ")) {
      expect(toggle, "Referenced by's control is in the application's link blue").not.toHaveClass(
        token
      );
    }
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    await user.click(toggle);
    expect(toggle, "Referenced by's control does not say the list is open").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    const list = await screen.findByRole("region", { name: "Referenced by" });
    expect(toggle, "Referenced by's control names no list it opens").toHaveAttribute(
      "aria-controls",
      list.id
    );
    expect(
      await screen.findByRole("button", { name: referencedByControlName(0) }),
      "Referenced by's control does not read the rows of the list it opened"
    ).toBe(toggle);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("in Details, Referenced by's Retry keeps the focus while the read it sent is out, and a second press sends none", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? Promise.reject(readFailure()) : Promise.resolve(NOTHING_REFERENCES)
  );
  const listReads = () =>
    getReferences.mock.calls.filter(([to, options]) => to === reference && options === undefined)
      .length;
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await screen.findByRole("region", { name: "Referenced by" });
    const retry = await within(list).findByRole("button", { name: "Retry" });

    getReferences.mockImplementationOnce(() => new Promise(() => undefined));
    const reads = listReads();
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    expect(listReads(), "Retry did not read the list again").toBe(reads + 1);
    await waitFor(() =>
      expect(
        retry,
        "Retry is not aria-disabled while the read it sent is out: it turned disabled, or still takes a press"
      ).toHaveAttribute("aria-disabled", "true")
    );
    expect(retry, "Retry turned disabled while the read it sent is out").toBeEnabled();
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );
    await user.keyboard("{Enter}");
    expect(listReads(), "a press of Retry while its read is out sent another").toBe(reads + 1);
    expect(document.activeElement, "Retry lost the focus at a second press").toBe(retry);
  } finally {
    stopBlurring();
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("in Details, Referenced by's line stands without the list's loading line while its Retry's read is out", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    details.answerList(() => new Promise(() => undefined));
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    expect(
      within(list).queryByText("Referenced by unavailable."),
      "the list holds no answer, but its failure line went as Retry's read went out"
    ).not.toBeNull();
    await waitFor(() =>
      expect(retry, "Retry takes a press while the read it sent is out").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(
      within(list).queryByText("Loading references…"),
      "the list says it loads beside the line that says it failed"
    ).toBeNull();
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry, pressed after the list's first read failed, hands its focus to Referenced by's control once the list answers with nothing", async () => {
  const details = referencedByDetails();

  try {
    const { control, list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );
    await act(async () => answer.resolve(NOTHING_REFERENCES));
    await within(list).findByText("Nothing references this yet.");
    expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument();
    await settleFocus();
    expect(
      document.activeElement,
      "the read Retry sent answered with nothing to list, and the focus fell to the page's body rather than to Referenced by's control"
    ).toBe(control);
  } finally {
    details.restore();
  }
});

function referencedByDetails() {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const listKey = ["references", "to", buildDispatchReference({ key: "CORE-1", kind: "issue" })];
  let listAnswer = (): Promise<GraphReferences> => Promise.reject(readFailure());
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? listAnswer() : Promise.resolve(NOTHING_REFERENCES)
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();
  const answerList = (answer: () => Promise<GraphReferences>) => {
    listAnswer = answer;
  };
  const readListAgain = () =>
    act(() => queryClient.refetchQueries({ exact: true, queryKey: listKey }));
  return {
    answerList,
    listKey,
    open: async () => {
      const control = await screen.findByRole("button", {
        name: referencedByControlName(undefined),
      });
      await user.click(control);
      const list = await screen.findByRole("region", { name: "Referenced by" });
      return { control, list, retry: await within(list).findByRole("button", { name: "Retry" }) };
    },
    queryClient,
    readListAgain,
    restore: () => {
      stopBlurring();
      unmount();
      getReferences.mockRestore();
      restore();
    },
    user,
  };
}

function titlesRetryDetails() {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-4"] });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const titles = spyOn(api, "getReferenceTargets")
    .mockImplementation(() => new Promise(() => undefined))
    .mockRejectedValueOnce(readFailure())
    .mockRejectedValueOnce(readFailure());
  const pressed = Promise.withResolvers<ReferenceTargets>();
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const pressedFor = referenceTargetsQuery([blocker]).queryKey;
  const otherBlocker = buildDispatchReference({ key: "CORE-4", kind: "issue" });
  const otherSet = referenceTargetsQuery([otherBlocker]).queryKey;
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const blockedBy = () => within(detailsRow(PROPERTY_LABELS.blocked_by));
  const drawBlockers = (keys: string[]) =>
    drawIssue(getIssue, queryClient, { ...issue, blocked_by: keys });
  return {
    answerPress: () => pressed.resolve(issueNames([blocker], { "CORE-3": "Fix the build" })),
    blockedBy,
    drawBlockers,
    failPress: () => pressed.reject(readFailure()),
    otherBlocker,
    otherSet,
    press: async () => {
      await waitFor(() =>
        expect(blockedBy().getByRole("alert")).toHaveTextContent(TITLES_READ_FAILED)
      );
      drawBlockers(["CORE-3"]);
      await waitFor(() => expect(queryClient.getQueryState(pressedFor)?.errorUpdateCount).toBe(1));
      const retry = await blockedBy().findByRole("button", { name: CONTROL_LABELS.retry });
      titles.mockImplementationOnce(() => pressed.promise);
      act(() => retry.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(retry).toHaveAttribute("aria-busy", "true"));
      return retry;
    },
    pressedFor,
    queryClient,
    restore: () => {
      unmount();
      titles.mockRestore();
      getReferences.mockRestore();
      restore();
    },
    titles,
    user,
  };
}

test("in Details, Referenced by's Retry hands its focus to the list's first link once the read it sent answers", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    expect(document.activeElement, "Retry lost the focus while the read it sent is out").toBe(
      retry
    );

    await act(async () => answer.resolve(WAITER_REFERENCES));
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the read Retry sent answered, and the focus fell to the page's body rather than to the list's first link"
    ).toBe(within(list).getAllByRole("link")[0]);
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's line, gone as an event's read of the list answers, leaves the focus its Retry held on the page's body", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    act(() => retry.focus());
    await details.readListAgain();
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read of the list answered, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
    expect(
      within(list).getAllByRole("link")[0],
      "the list's first link took the focus"
    ).not.toHaveFocus();
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry whose read failed again hands nothing on once an event's read of the list answers", async () => {
  const details = referencedByDetails();

  try {
    const { list, retry } = await details.open();
    const answer = Promise.withResolvers<GraphReferences>();
    details.answerList(() => answer.promise);
    act(() => retry.focus());
    await details.user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    await act(async () => answer.reject(readFailure()));
    await waitFor(() =>
      expect(retry, "Retry still refuses a press after its read failed again").not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(document.activeElement, "Retry lost the focus as the read it sent failed again").toBe(
      retry
    );

    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    await details.readListAgain();
    await waitFor(() =>
      expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read of the list answered after Retry's read failed, and the focus left the page's body"
    ).toBe(document.body);
    expect(
      within(list).getAllByRole("link")[0],
      "the list's first link took the focus"
    ).not.toHaveFocus();
  } finally {
    details.restore();
  }
});

test("in Details, a refresh that fails over the list Referenced by holds keeps the list and draws no line", async () => {
  const details = referencedByDetails();

  try {
    details.answerList(() => Promise.resolve(WAITER_REFERENCES));
    await details.user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await screen.findByRole("region", { name: "Referenced by" });
    await within(list).findAllByRole("link");
    details.answerList(() => Promise.reject(readFailure()));
    await details.readListAgain();
    const read = details.queryClient.getQueryState(details.listKey);
    expect(
      [read?.status, read?.data !== undefined],
      "the list was not read again with a failure over the answer it holds"
    ).toEqual(["error", true]);
    expect(
      within(list).queryByText("Referenced by unavailable."),
      "Referenced by says a failure over the list it holds"
    ).toBeNull();
    expect(
      within(list).queryByRole("button", { name: "Retry" }),
      "Referenced by offers a Retry of a read that holds its answer"
    ).toBeNull();
    expect(list, "Referenced by took away the list a failed refresh left it").toHaveTextContent(
      "Ship the release"
    );
  } finally {
    details.restore();
  }
});

test("in Details, Referenced by's Retry pressed at a count of 0 hands its focus to References' heading", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? Promise.reject(readFailure()) : Promise.resolve(NOTHING_REFERENCES)
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await screen.findByRole("region", { name: "Referenced by" });
    const retry = await within(list).findByRole("button", { name: "Retry" });
    drawIssue(getIssue, queryClient, { ...issue, referenced_by_count: 0 });
    await screen.findByText(referencedByControlName(0));

    getReferences.mockResolvedValue(NOTHING_REFERENCES);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await within(list).findByText("Nothing references this yet.");
    expect(retry, "the list answered, but its Retry is still drawn").not.toBeInTheDocument();
    await settleFocus();
    expect(
      document.activeElement,
      "Retry's read answered at a count of 0, and the focus fell to the page's body rather than to References' heading"
    ).toBe(screen.getByRole("button", { name: MARGIN_SECTION_NAMES.references }));
  } finally {
    stopBlurring();
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

test("outside Details, Referenced by draws its line over the list it holds, and its Retry is held while the read it sent is out", async () => {
  const user = userEvent.setup();
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ReferencedBy reference={reference} />
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await screen.findByText("Nothing references this yet.");
    getReferences.mockRejectedValueOnce(readFailure());
    await act(() => queryClient.refetchQueries({ queryKey: ["references", "to", reference] }));
    const retry = await screen.findByRole("button", { name: "Retry" });
    expect(
      screen.queryByText("Nothing references this yet."),
      "outside Details, the line took away the list it is drawn over"
    ).toBeInTheDocument();
    getReferences.mockImplementationOnce(() => new Promise(() => undefined));
    await user.click(retry);
    await waitFor(() =>
      expect(retry, "Retry outside Details is not held while its read is out").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(retry, "Retry outside Details is disabled while its read is out").not.toBeDisabled();
  } finally {
    view.unmount();
    queryClient.clear();
    getReferences.mockRestore();
  }
});

test("closing References or Details takes an open Referenced by list, and its read, off the page", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const { queryClient, redraw, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const listReaders = () =>
    (
      queryClient.getQueryCache().find({ exact: true, queryKey: ["references", "to", reference] })
        ?.observers ?? []
    ).filter((observer) => observer.options.enabled !== false).length;

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    const list = await screen.findByRole("region", { name: "Referenced by" });
    expect(listReaders(), "the open Referenced by list does not read what references it").toBe(1);

    const references = screen.getByRole("button", { name: MARGIN_SECTION_NAMES.references });
    await user.click(references);
    expect(references).toHaveAttribute("aria-expanded", "false");
    expect(list, "a closed References still draws the Referenced by list").not.toBeInTheDocument();
    expect(listReaders(), "a closed References still reads what references the issue").toBe(0);

    await user.click(references);
    expect(
      await screen.findByRole("region", { name: "Referenced by" }),
      "References opened again without the Referenced by list the reader left open"
    ).toBeInTheDocument();

    redraw(SHUT_DRAWER);
    expect(
      screen.queryByRole("region", { name: "Referenced by" }),
      "a closed Details still draws the Referenced by list"
    ).not.toBeInTheDocument();
    expect(listReaders(), "a closed Details still reads what references the issue").toBe(0);

    redraw(OPEN_DRAWER);
    expect(
      await screen.findByRole("region", { name: "Referenced by" }),
      "Details opened again without the Referenced by list the reader left open"
    ).toBeInTheDocument();
    expect(listReaders(), "the list drawn again does not read what references the issue").toBe(1);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.margin-sections"));
  }
});

test("in Details, a window focus past 30 s reads no blocker's title, Blocks, Blocks' titles, Referenced by or project again", async () => {
  const user = userEvent.setup();
  const { getIssue, getMyState, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"], referenced_by_count: 3 });
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const waiter = buildDispatchReference({ key: "CORE-12", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (_to, options) => ({
    edges: options?.kind === "blocked_by" ? [waitingEdge("CORE-12", "Wire the release")] : [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  }));
  const listReads = () =>
    getReferences.mock.calls.filter(([to, options]) => to === reference && options === undefined)
      .length;
  const client = appClient();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER, client);

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    await waitFor(() => {
      expect(titleReads(titles, blocker)).toBe(1);
      expect(blocksReads(getReferences, reference)).toBe(1);
      expect(titleReads(titles, waiter)).toBe(1);
      expect(listReads()).toBe(1);
      expect(api.listProjects).toHaveBeenCalledTimes(1);
      expect(client.isFetching({ predicate: (query) => !isLiveQuery(query) })).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    expect(
      titleReads(titles, blocker),
      "a window focus read the titles of the issues this one waits on again"
    ).toBe(1);
    expect(
      blocksReads(getReferences, reference),
      "a window focus read what waits on the issue again"
    ).toBe(1);
    expect(
      titleReads(titles, waiter),
      "a window focus read the titles of the issues that wait on this one again"
    ).toBe(1);
    expect(listReads(), "a window focus read what references the issue again").toBe(1);
    expect(api.listProjects, "a window focus read the projects again").toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    titles.mockRestore();
    getReferences.mockRestore();
    restore();
    restoreWindowFocus();
  }
});

test("the add menu opens the control the panel draws, under the name exported for it", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    expect(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) }),
      "the panel draws no blocked-by control under the name exported for it"
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.blocked_by }));
    expect(
      await screen.findByLabelText("Issues CORE-1 waits on"),
      "the menu entry reached no control, so picking it opened nothing"
    ).toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("the add menu opened by the keyboard takes the focus, walks by the arrows and gives it back on Escape", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const escapes = watchEscapes();
  const { unmount } = renderDetails();

  try {
    const add = await screen.findByRole("button", { name: CONTROL_LABELS.add });
    add.focus();
    await user.keyboard("{Enter}");
    const entries = await screen.findAllByRole("menuitem");
    expect(entries.length, "the add menu lists fewer than two entries to walk").toBeGreaterThan(1);
    await waitFor(() =>
      expect(document.activeElement, "the add menu opened with the focus left on Add").toBe(
        entries[0]
      )
    );
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement, "ArrowDown did not move to the next entry").toBe(entries[1]);
    await user.keyboard("{ArrowUp}");
    expect(document.activeElement, "ArrowUp did not move back to the first entry").toBe(entries[0]);
    await user.keyboard("{Escape}");
    expect(screen.queryByRole("menu"), "Escape left the add menu open").not.toBeInTheDocument();
    expect(document.activeElement, "Escape did not give the focus back to Add").toBe(add);
    expect(
      escapes.taken,
      "Escape in the add menu went on to the page's keys, which close Details on a phone"
    ).not.toContain(false);

    await user.keyboard("{Enter}");
    await waitFor(() => expect(document.activeElement).toBe(screen.getAllByRole("menuitem")[0]));
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(
        screen.getByLabelText(PROPERTY_LABELS.parent),
        "the menu's Parent opened no parent's editor"
      ).toHaveFocus()
    );
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

const noLivePriorities = {
  empty: "No priority is live now, so the list is empty.",
  priorities: [],
  priority_work_parked: { by_priority: {}, count: 0, issues: [] },
  work_under_no_priority: { by_project: {}, count: 0, issues: [] },
};

const oneLivePriority: Priorities = {
  empty: "",
  priorities: [
    {
      description: "",
      id: "evals-now",
      made_at: "2026-11-01T00:00:00Z",
      made_by: { id: "alice", kind: "user" },
      owner: "CORE controller",
      rank: "evals-now",
      state: "live",
      title: "Evals collecting data now",
      work: {
        by_status: {},
        claimed: 0,
        closed_last_7_days: 0,
        newest_event_at: null,
        open_asks: 0,
      },
    },
  ],
  priority_work_parked: { by_priority: {}, count: 0, issues: [] },
  work_under_no_priority: { by_project: {}, count: 0, issues: [] },
};

test("the add control is not drawn on a closed issue, nor when every property has a value", async () => {
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue(closedIssue);
  let view = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.parent, { selector: "[data-page-chrome]" });
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.add }),
      "the add control is drawn on a closed issue"
    ).not.toBeInTheDocument();
    view.unmount();

    getIssue.mockResolvedValue({
      ...issue,
      advances: [{ id: "PRI-7", inherited: false }],
      assignee: "alice",
      blocked_by: ["CORE-3"],
      components: {
        mode: "inherit",
        ids: ["api"],
        unknown: [],
        reason: null,
        inherited_from: "CORE-2",
      },
      due_date: "2026-12-03",
      labels: ["bug"],
      parent: "CORE-2",
      repo: "acme/widgets",
      resolved_repo: "acme/widgets",
      route: "role:legion-controller-core",
    });
    view = renderDetails();
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    expect(
      screen.queryByRole("button", { name: CONTROL_LABELS.add }),
      "the add control is drawn on an issue with a value for every property it lists"
    ).not.toBeInTheDocument();
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

async function expectAddMenuShut(
  user: UserEvent,
  getIssue: Mock<typeof api.getIssue>,
  queryClient: QueryClient,
  {
    away,
    back,
    change,
    entries,
  }: {
    readonly away: IssueDetails;
    readonly back: IssueDetails;
    readonly change: string;
    readonly entries?: readonly string[];
  }
): Promise<void> {
  await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
  const menu = await screen.findByRole("menu", { name: CONTROL_LABELS.add });
  expect(menu).toBeInTheDocument();
  if (entries !== undefined) {
    expect(
      within(menu)
        .getAllByRole("menuitem")
        .map((entry) => entry.textContent),
      `Add lists other than ${entries.join(", ")}`
    ).toEqual([...entries]);
  }
  drawIssue(getIssue, queryClient, away);
  await waitFor(() => expect(addMenuControl(), `${change} left Add on the page`).toBeNull());
  drawIssue(getIssue, queryClient, back);
  const add = await screen.findByRole("button", { name: CONTROL_LABELS.add });
  expect(add, "Add came back with its menu open").toHaveAttribute("aria-expanded", "false");
  expect(screen.queryByRole("menu"), "Add came back with its menu drawn").not.toBeInTheDocument();
}

test("a close made elsewhere shuts Add's open menu, so a reopen draws Add with its menu closed", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();

  try {
    await expectAddMenuShut(user, getIssue, queryClient, {
      away: closedIssue,
      back: issue,
      change: "the close",
    });
  } finally {
    unmount();
    restore();
  }
});

const orphan: IssueDetails = {
  ...issue,
  advances: [{ id: "PRI-7", inherited: false }],
  assignee: "alice",
  blocked_by: ["CORE-3"],
  components: {
    mode: "inherit",
    ids: ["api"],
    unknown: [],
    reason: null,
    inherited_from: "CORE-2",
  },
  due_date: "2026-12-03",
  labels: ["bug"],
  parent: null,
  repo: "acme/widgets",
  resolved_repo: "acme/widgets",
  route: "role:legion-controller-core",
};

test("a value set elsewhere for Add's last entry shuts its open menu, so Add comes back with its menu closed", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue(orphan);
  const { queryClient, unmount } = renderDetails();

  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    await expectAddMenuShut(user, getIssue, queryClient, {
      away: { ...orphan, parent: "CORE-2" },
      back: orphan,
      change: "the parent",
      entries: [PROPERTY_LABELS.parent],
    });
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("removing the last label draws Add, whose Labels the row's control now answers", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const full: IssueDetails = {
    ...issue,
    advances: [{ id: "PRI-7", inherited: false }],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    components: {
      mode: "inherit",
      ids: ["api"],
      unknown: [],
      reason: null,
      inherited_from: "CORE-2",
    },
    due_date: "2026-12-03",
    labels: ["bug"],
    parent: "CORE-2",
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    route: "role:legion-controller-core",
  };
  getIssue.mockResolvedValue(full);
  patchIssue.mockImplementation(async (_key, update) =>
    narrowIssue({ ...full, labels: [...(update.labels ?? full.labels ?? [])] })
  );
  const view = renderDetails();
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.add })).not.toBeInTheDocument();
    await user.click(
      screen.getByRole("button", {
        name: labelsControlName("CORE-1", {
          labels: ["bug"],
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      })
    );
    await user.click(await screen.findByRole("option", { name: "bug" }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(
      await screen.findByRole("button", {
        name: labelsControlName("CORE-1", {
          labels: [],
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      }),
      "the label was not removed"
    ).toBeInTheDocument();
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: CONTROL_LABELS.add }),
        "Labels has no value and its control is drawn, but Details draws no Add"
      ).toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      await screen.findByRole("menuitem", { name: PROPERTY_LABELS.labels }),
      "the add menu lists no Labels for the control the row draws"
    ).toBeInTheDocument();
  } finally {
    view.unmount();
    listIssues.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("Advances opens the priorities' picker with the focus in its search box, and Escape gives the focus back and writes nothing", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue({
    ...issue,
    advances: [],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    components: {
      mode: "inherit",
      ids: ["api"],
      unknown: [],
      reason: null,
      inherited_from: "CORE-2",
    },
    due_date: "2026-12-03",
    labels: ["bug"],
    parent: "CORE-2",
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    route: "role:legion-controller-core",
  });
  const view = renderDetails();
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.advances }));
    expect(
      await screen.findByRole("combobox", { name: CONTROL_LABELS.priority_to_advance }),
      "the menu's Advances opened no priorities' picker"
    ).toHaveFocus();
    await user.keyboard("{Escape}");
    expect(
      await screen.findByRole("button", { name: addPriorityControlName("CORE-1") }),
      "the priority's add control did not take the focus back as the picker closed"
    ).toHaveFocus();
    expect(patchIssue, "a picker closed with nothing ticked wrote").not.toHaveBeenCalled();
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

async function evalsOption(): Promise<HTMLElement> {
  const listbox = await screen.findByRole("listbox", { name: "Priorities options" });
  return within(listbox).findByRole("option", { name: /Evals collecting data now$/ });
}

async function toggleEvals(user: UserEvent, trigger: HTMLElement): Promise<void> {
  act(() => trigger.focus());
  await user.keyboard("{Enter}");
  await evalsOption();
  await user.keyboard("{Enter}{Escape}");
}

function advancesRowTrigger(): HTMLElement {
  return within(detailsRow(PROPERTY_LABELS.advances)).getByRole("button", {
    name: priorityTriggerName("CORE-1", false),
  });
}

function addMenuControl(): Element | null {
  return document.querySelector(
    `[aria-haspopup="menu"][aria-label="${CSS.escape(CONTROL_LABELS.add)}"]`
  );
}

test("Add lists no entry whose control is disabled, and lists it again once it is enabled", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue({
    ...issue,
    advances: [],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    components: {
      mode: "inherit",
      ids: ["api"],
      unknown: [],
      reason: null,
      inherited_from: "CORE-2",
    },
    due_date: "2026-12-03",
    labels: ["bug"],
    parent: "CORE-2",
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    route: "role:legion-controller-core",
  });
  const save = Promise.withResolvers<never>();
  patchIssue.mockImplementationOnce(() => save.promise);
  const view = renderDetails();
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.advances }));
    await user.click(await evalsOption());
    await user.keyboard("{Escape}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    const control = await screen.findByRole("button", {
      name: savingPriorityTriggerName("CORE-1", CONTROL_NAME_WORDS),
    });
    await waitFor(() =>
      expect(usableControl(control), "the control still takes a press while its write is out").toBe(
        false
      )
    );
    expect(
      addMenuControl(),
      "Add lists Advances while its control is disabled, so a press on it opens nothing"
    ).toBeNull();
    await act(async () =>
      save.reject(new ApiError(409, { code: "REVISION_CONFLICT", error: "the revision moved" }))
    );
    await waitFor(() =>
      expect(
        usableControl(screen.getByRole("button", { name: addPriorityControlName("CORE-1") })),
        "the control still takes no press"
      ).toBe(true)
    );
    await waitFor(() =>
      expect(
        addMenuControl(),
        "Advances has no value and its control is enabled again, but Details draws no Add"
      ).not.toBeNull()
    );
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

const advancesOnly: IssueDetails = {
  ...issue,
  advances: [],
  assignee: "alice",
  blocked_by: ["CORE-3"],
  components: {
    mode: "inherit",
    ids: ["api"],
    unknown: [],
    reason: null,
    inherited_from: "CORE-2",
  },
  due_date: "2026-12-03",
  labels: ["bug"],
  parent: "CORE-2",
  repo: "acme/widgets",
  resolved_repo: "acme/widgets",
  route: "role:legion-controller-core",
};

function setAttributeUntil(element: Element, name: string, value: string): () => void {
  element.setAttribute(name, value);
  return () => element.removeAttribute(name);
}

const refusals = [
  ["disabled", (control: HTMLElement) => setAttributeUntil(control, "disabled", "")],
  [
    'aria-disabled="true"',
    (control: HTMLElement) => setAttributeUntil(control, "aria-disabled", "true"),
  ],
  [
    "under an element that is hidden",
    (_control: HTMLElement, around: HTMLElement) => setAttributeUntil(around, "hidden", ""),
  ],
  [
    "under an element that is inert",
    (_control: HTMLElement, around: HTMLElement) => setAttributeUntil(around, "inert", ""),
  ],
  [
    'under an element that is aria-hidden="true"',
    (_control: HTMLElement, around: HTMLElement) =>
      setAttributeUntil(around, "aria-hidden", "true"),
  ],
  [
    "under an element that is not drawn",
    (_control: HTMLElement, around: HTMLElement) => {
      around.style.display = "none";
      return () => around.style.removeProperty("display");
    },
  ],
  [
    "under an element of visibility: hidden",
    (_control: HTMLElement, around: HTMLElement) => {
      around.style.visibility = "hidden";
      return () => around.style.removeProperty("visibility");
    },
  ],
  [
    "under an element whose class the stylesheet draws as nothing",
    (_control: HTMLElement, around: HTMLElement) => {
      const sheet = document.createElement("style");
      sheet.textContent = ".drawn-as-nothing { display: none; }";
      document.head.append(sheet);
      around.classList.add("drawn-as-nothing");
      return () => {
        around.classList.remove("drawn-as-nothing");
        sheet.remove();
      };
    },
  ],
  [
    "renamed in place",
    (control: HTMLElement) => {
      const name = control.getAttribute("aria-label") ?? "";
      control.setAttribute("aria-label", `${name}, renamed`);
      return () => control.setAttribute("aria-label", name);
    },
  ],
  [
    "removed from the page",
    (control: HTMLElement) => {
      const parent = control.parentNode;
      const next = control.nextSibling;
      control.remove();
      return () => {
        parent?.insertBefore(control, next);
      };
    },
  ],
] as const;

test.each(refusals)(
  "Add lists no entry whose control is %s, and lists it again once it is not",
  async (_name, refuse) => {
    const user = userEvent.setup();
    const { getIssue, restore } = stubIssueApi();
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
    getIssue.mockResolvedValue(advancesOnly);
    const view = renderDetails();
    try {
      await screen.findByRole("link", { name: "CORE-3" });
      await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
      expect(
        screen.getAllByRole("menuitem").map((entry) => entry.textContent),
        "Add lists other than Advances"
      ).toEqual([PROPERTY_LABELS.advances]);
      await user.keyboard("{Escape}");
      const control = screen.getByRole("button", { name: addPriorityControlName("CORE-1") });
      let undo = () => {};
      await act(async () => {
        undo = refuse(control, screen.getByTestId("issue-advances"));
      });
      await waitFor(() =>
        expect(addMenuControl(), "Add lists Advances while its control takes no press").toBeNull()
      );
      await act(async () => undo());
      await waitFor(() =>
        expect(
          addMenuControl(),
          "Advances' control takes a press again, but Details draws no Add"
        ).not.toBeNull()
      );
    } finally {
      view.unmount();
      priorities.mockRestore();
      restore();
    }
  }
);

const FIRST_ADDED: readonly (readonly [
  string,
  IssueDetails,
  boolean,
  (row: HTMLElement) => HTMLElement,
])[] = [
  [
    "the Advances row's picker trigger",
    { ...advancesOnly, advances: [{ id: "evals-now", inherited: false }] },
    false,
    (row) => within(row).getByRole("button", { name: priorityTriggerName("CORE-1", false) }),
  ],
  [
    "the link of the priority added, on an issue closed meanwhile",
    {
      ...advancesOnly,
      advances: [{ id: "evals-now", inherited: false }],
      closed_at: "2026-09-10T00:00:00Z",
      status: "done",
    },
    true,
    (row) => within(row).getByRole("link", { name: /Evals collecting data now$/ }),
  ],
];

test.each(FIRST_ADDED)(
  "the first priority added hands the focus from the add control beside Add to %s",
  async (name, readBack, disabled, focused) => {
    const user = userEvent.setup();
    const { getIssue, patchIssue, restore } = stubIssueApi();
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
    getIssue.mockResolvedValue(advancesOnly);
    const view = renderDetails();
    try {
      const control = await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
      const reread = Promise.withResolvers<IssueDetails>();
      getIssue.mockImplementation(() => reread.promise);
      await toggleEvals(user, control);
      await waitFor(() =>
        expect(
          document.activeElement,
          "the add landed, and the line gave the focus back to no add control beside Add"
        ).toBe(
          screen.queryByRole("button", {
            name: savingPriorityTriggerName("CORE-1", CONTROL_NAME_WORDS),
          })
        )
      );
      await act(async () => reread.resolve(readBack));
      const row = await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
      expect(
        within(row).getByRole("button", { name: priorityTriggerName("CORE-1", false) }),
        disabled
          ? "the Advances row's picker trigger is not disabled on a closed issue"
          : "the Advances row's picker trigger is disabled on an open issue"
      ).toHaveProperty("disabled", disabled);
      expect(
        document.activeElement,
        `the line moved into the Advances row, and the focus fell to the page rather than to ${name}`
      ).toBe(focused(row));
      expect(patchIssue, "other than one write went out").toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      priorities.mockRestore();
      restore();
    }
  }
);

const LAST_REMOVED: readonly (readonly [string, IssueDetails, boolean, () => HTMLElement])[] = [
  [
    "the add control beside Add",
    advancesOnly,
    false,
    () => screen.getByRole("button", { name: addPriorityControlName("CORE-1") }),
  ],
  [
    "Development's heading, on an issue closed meanwhile",
    { ...advancesOnly, closed_at: "2026-09-10T00:00:00Z", status: "done" },
    true,
    () => screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development }),
  ],
];

test.each(LAST_REMOVED)(
  "removing the last priority hands the focus from its picker's trigger to %s",
  async (name, readBack, disabled, focused) => {
    const user = userEvent.setup();
    const { getIssue, patchIssue, restore } = stubIssueApi();
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
    getIssue.mockResolvedValue({
      ...advancesOnly,
      advances: [{ id: "evals-now", inherited: false }],
    });
    const view = renderDetails();
    try {
      const trigger = await waitFor(advancesRowTrigger);
      const reread = Promise.withResolvers<IssueDetails>();
      getIssue.mockImplementation(() => reread.promise);
      const reads = getIssue.mock.calls.length;
      await toggleEvals(user, trigger);
      await waitFor(() =>
        expect(
          getIssue.mock.calls.length,
          "the removal landed, and the issue was not read again"
        ).toBeGreaterThan(reads)
      );
      expect(
        trigger,
        "the trigger took a press again before the new read was drawn"
      ).toHaveAttribute("aria-disabled", "true");
      expect(document.activeElement, "the trigger lost the focus before the line moved").toBe(
        trigger
      );
      await act(async () => reread.resolve(readBack));
      await waitFor(() =>
        expect(
          screen.queryByText(PROPERTY_LABELS.advances, {
            exact: true,
            selector: "[data-page-chrome]",
          }),
          "the issue advances nothing, and Details still draws the Advances row"
        ).toBeNull()
      );
      expect(
        screen.getByRole("button", { name: addPriorityControlName("CORE-1") }),
        disabled
          ? "the add control beside Add is not disabled on a closed issue"
          : "the add control beside Add is disabled on an open issue"
      ).toHaveProperty("disabled", disabled);
      expect(
        document.activeElement,
        `the line moved back beside Add, and the focus fell to the page rather than to ${name}`
      ).toBe(focused());
      expect(patchIssue, "other than one write went out").toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      priorities.mockRestore();
      restore();
    }
  }
);

function advancingEvals(revision: number): IssueDetails {
  return {
    ...advancesOnly,
    advances: [{ id: "evals-now", inherited: false }],
    advances_revision: revision,
  };
}

test("the last priority removed hands the focus from its picker's trigger to the add control beside Add when the row leaves after the write settled", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancingEvals(4));
  const removed: IssueDetails = { ...advancesOnly, advances_revision: 5 };
  patchIssue.mockImplementationOnce(async (_key, input) => patchAnswer(removed, input));
  const { queryClient, unmount } = renderDetails();
  try {
    const trigger = await waitFor(advancesRowTrigger);
    await toggleEvals(user, trigger);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(
        trigger,
        "the trigger still refuses a press after its write settled"
      ).not.toHaveAttribute("aria-disabled")
    );
    expect(document.activeElement, "the trigger lost the focus before the row left").toBe(trigger);

    drawIssue(getIssue, queryClient, removed);
    await waitFor(() =>
      expect(
        screen.queryByText(PROPERTY_LABELS.advances, {
          exact: true,
          selector: "[data-page-chrome]",
        }),
        "the issue advances nothing, and Details still draws the Advances row"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the reader's own removal moved the line after its write settled, and the focus fell to the page rather than to the add control beside Add"
    ).toBe(screen.getByRole("button", { name: addPriorityControlName("CORE-1") }));
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the last priority removed with no answer hands the focus from its picker's trigger to the add control beside Add when the row leaves after the write settled", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancingEvals(4));
  patchIssue.mockRejectedValueOnce(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  const { queryClient, unmount } = renderDetails();
  try {
    const trigger = await waitFor(advancesRowTrigger);
    await toggleEvals(user, trigger);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(
        trigger,
        "the trigger still refuses a press after its write settled"
      ).not.toHaveAttribute("aria-disabled")
    );
    const write = queryClient.getMutationCache().getAll().at(-1)?.state;
    expect(write?.status, "the removal answered KEY_COMMITTED did not land").toBe("success");
    expect(write?.data, "the removal answered KEY_COMMITTED landed with an answer").toBeNull();
    expect(document.activeElement, "the trigger lost the focus before the row left").toBe(trigger);

    drawIssue(getIssue, queryClient, { ...advancesOnly, advances_revision: 5 });
    await waitFor(() =>
      expect(
        screen.queryByText(PROPERTY_LABELS.advances, {
          exact: true,
          selector: "[data-page-chrome]",
        }),
        "the issue advances nothing, and Details still draws the Advances row"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the reader's own removal, landed with no answer, moved the line after its write settled, and the focus fell to the page rather than to the add control beside Add"
    ).toBe(screen.getByRole("button", { name: addPriorityControlName("CORE-1") }));
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the last priority taken away elsewhere after the reader's own removal landed leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancingEvals(4));
  const removed: IssueDetails = { ...advancesOnly, advances_revision: 5 };
  patchIssue.mockImplementationOnce(async (_key, input) => patchAnswer(removed, input));
  const { queryClient, unmount } = renderDetails();
  try {
    const trigger = await waitFor(advancesRowTrigger);
    getIssue.mockResolvedValue(removed);
    await toggleEvals(user, trigger);
    await waitFor(() =>
      expect(
        document.activeElement,
        "the reader's own removal moved the line, and the focus did not go to the add control beside Add"
      ).toBe(screen.queryByRole("button", { name: addPriorityControlName("CORE-1") }))
    );

    drawIssue(getIssue, queryClient, advancingEvals(6));
    const again = await waitFor(advancesRowTrigger);
    act(() => again.focus());
    drawIssue(getIssue, queryClient, { ...advancesOnly, advances_revision: 7 });
    await waitFor(() =>
      expect(
        screen.queryByText(PROPERTY_LABELS.advances, {
          exact: true,
          selector: "[data-page-chrome]",
        }),
        "the issue advances nothing, and Details still draws the Advances row"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "another session took the last priority away after the reader's removal landed, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the line moved into the Advances row by a priority an issue above gains after the reader's own removal landed leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancingEvals(4));
  const removed: IssueDetails = { ...advancesOnly, advances_revision: 5 };
  patchIssue.mockImplementationOnce(async (_key, input) => patchAnswer(removed, input));
  const { queryClient, unmount } = renderDetails();
  try {
    const trigger = await waitFor(advancesRowTrigger);
    getIssue.mockResolvedValue(removed);
    await toggleEvals(user, trigger);
    const control = await waitFor(() => {
      const beside = screen.getByRole("button", { name: addPriorityControlName("CORE-1") });
      expect(
        document.activeElement,
        "the reader's own removal moved the line, and the focus did not go to the add control beside Add"
      ).toBe(beside);
      return beside;
    });
    await waitFor(() =>
      expect(
        control,
        "the add control beside Add still refuses a press after the removal settled"
      ).not.toHaveAttribute("aria-disabled")
    );

    drawIssue(getIssue, queryClient, {
      ...removed,
      advances: [{ id: "evals-now", inherited: true }],
    });
    await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "an issue above gained a priority after the reader's removal landed, and the focus left the page's body though no press of theirs moved the line"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the line moved into the Advances row elsewhere after the reader's own add to another issue landed leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancesOnly);
  patchIssue.mockImplementationOnce(async (_key, input) =>
    patchAnswer({ ...advancingEvals(5), key: "CORE-9" }, input)
  );
  const queryClient = detailsQueryClient();
  const otherPage = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <NoTooltips>
          <IssuePriorityLine disabled={false} issue={{ ...advancesOnly, key: "CORE-9" }} />
        </NoTooltips>
      </QueryClientProvider>
    </MemoryRouter>
  );
  let unmount = otherPage.unmount;
  try {
    await toggleEvals(
      user,
      await screen.findByRole("button", { name: priorityTriggerName("CORE-9", false) })
    );
    await waitFor(() =>
      expect(
        queryClient.getMutationCache().getAll().at(-1)?.state.status,
        "the reader's add to CORE-9 did not land"
      ).toBe("success")
    );
    expect(patchIssue.mock.calls.map(([key]) => key)).toEqual(["CORE-9"]);
    otherPage.unmount();

    unmount = renderDetails(undefined, undefined, queryClient).unmount;
    const control = await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
    act(() => control.focus());
    drawIssue(getIssue, queryClient, advancingEvals(5));
    await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "another session moved the line after the reader's add to another issue landed, and the focus left the page's body though no write to this issue moved it"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

async function addFirstPriority(user: UserEvent): Promise<void> {
  await toggleEvals(
    user,
    await screen.findByRole("button", { name: addPriorityControlName("CORE-1") })
  );
}

test("a refused first priority whose read draws another session's priority leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancesOnly);
  patchIssue.mockImplementationOnce(() => Promise.reject(advancesRefusal()));
  const view = renderDetails();
  try {
    await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
    const reread = Promise.withResolvers<IssueDetails>();
    getIssue.mockImplementation(() => reread.promise);
    await addFirstPriority(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(
        document.activeElement,
        "the line gave the focus back to no add control beside Add"
      ).toBe(
        screen.queryByRole("button", {
          name: savingPriorityTriggerName("CORE-1", CONTROL_NAME_WORDS),
        })
      )
    );
    await act(async () =>
      reread.resolve({ ...advancesOnly, advances: [{ id: "PRI-9", inherited: false }] })
    );
    await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "the refused write's read moved the line, and the focus left the page's body though the reader's write saved nothing"
    ).toBe(document.body);
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

test("an event's read of another session's first priority while the reader's is out leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancesOnly);
  patchIssue.mockImplementationOnce(() => new Promise(() => undefined));
  const { queryClient, unmount } = renderDetails();
  try {
    await addFirstPriority(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    const control = await screen.findByRole("button", {
      name: savingPriorityTriggerName("CORE-1", CONTROL_NAME_WORDS),
    });
    await waitFor(() => expect(document.activeElement).toBe(control));
    expect(
      control,
      "the add control does not refuse a press while the write is out"
    ).toHaveAttribute("aria-disabled", "true");
    drawIssue(getIssue, queryClient, {
      ...advancesOnly,
      advances: [{ id: "PRI-9", inherited: false }],
    });
    await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read moved the line while the reader's write was out, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("a refused first priority whose set an event's read draws after the write ended leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancesOnly);
  patchIssue.mockImplementationOnce(() => Promise.reject(advancesRefusal()));
  const { queryClient, unmount } = renderDetails();
  try {
    await addFirstPriority(user);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    const control = await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
    await waitFor(() =>
      expect(
        control,
        "the add control still refuses a press after the refused write ended"
      ).not.toHaveAttribute("aria-disabled")
    );
    expect(
      document.activeElement,
      "the add control beside Add lost the focus as the write was refused"
    ).toBe(control);

    drawIssue(getIssue, queryClient, {
      ...advancesOnly,
      advances: [{ id: "evals-now", inherited: false }],
    });
    await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "an event's read drew the set of the reader's refused write after it ended, and the focus left the page's body though that write saved nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("on a closed issue, the last priority taken away elsewhere leaves the focus of its link on the page's body", async () => {
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  const closed: IssueDetails = {
    ...advancesOnly,
    advances: [{ id: "evals-now", inherited: false }],
    closed_at: "2026-09-10T00:00:00Z",
    status: "done",
  };
  getIssue.mockResolvedValue(closed);
  const { queryClient, unmount } = renderDetails();
  try {
    const link = await waitFor(() =>
      within(detailsRow(PROPERTY_LABELS.advances)).getByRole("link")
    );
    act(() => link.focus());
    act(() => queryClient.setQueryData(issueQuery("CORE-1").queryKey, { ...closed, advances: [] }));
    await waitFor(() =>
      expect(
        screen.queryByText(PROPERTY_LABELS.advances, {
          exact: true,
          selector: "[data-page-chrome]",
        }),
        "the issue advances nothing, and Details still draws the Advances row"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the Advances row went on a closed issue, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the line moved by a write elsewhere into an Advances row at the cap leaves the focus of the add control beside Add on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancesOnly);
  const { queryClient, unmount } = renderDetails();
  try {
    const control = await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
    act(() => control.focus());
    const atCap = Array.from({ length: MAX_ISSUE_ADVANCES }, (_, index) => ({
      id: `priority-${index + 1}`,
      inherited: false,
    }));
    act(() =>
      queryClient.setQueryData(issueQuery("CORE-1").queryKey, {
        ...advancesOnly,
        advances: atCap,
      })
    );
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
    await settleFocus();
    expect(
      document.activeElement,
      "the line moved into the Advances row at the cap, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);

    await user.click(
      within(row).getByRole("button", { name: priorityTriggerName("CORE-1", false) })
    );
    const evals = await evalsOption();
    await user.click(evals);
    expect(evals, "the picker at the cap ticked one priority more").toHaveAttribute(
      "aria-selected",
      "false"
    );
    expect(
      screen.getByText(STATE_LINES.advances_at_cap),
      "the picker at the cap refused one priority more and said nothing of why"
    ).toBeInTheDocument();
    await user.keyboard("{Escape}");
    expect(patchIssue, "the picker at the cap wrote").not.toHaveBeenCalled();
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

test("with no checkVisibility, Add still lists a control that takes a press", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue(advancesOnly);
  const checkVisibility = Object.getOwnPropertyDescriptor(Element.prototype, "checkVisibility");
  let unmount = () => {};
  try {
    Reflect.deleteProperty(Element.prototype, "checkVisibility");
    unmount = renderDetails().unmount;
    expect(checkVisibility, "the DOM has no checkVisibility of its own to take away").toBeDefined();
    expect(typeof document.body.checkVisibility).toBe("undefined");
    await screen.findByRole("link", { name: "CORE-3" });
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "with no checkVisibility, Add does not list Advances, whose control takes a press"
    ).toEqual([PROPERTY_LABELS.advances]);
    expect(
      usableControl(document.createElement("button")),
      "with no checkVisibility, a control that is not on the page takes a press"
    ).toBe(false);
  } finally {
    unmount();
    if (checkVisibility !== undefined) {
      Object.defineProperty(Element.prototype, "checkVisibility", checkVisibility);
    }
    priorities.mockRestore();
    restore();
  }
});

test("Add reads no control on a change inside Details' history, and reads one on a change of a control outside it", async () => {
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const getReferences = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  getIssue.mockResolvedValue(advancesOnly);
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  let visibility: Mock<Element["checkVisibility"]> | undefined;
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    const history = await screen.findByTestId("issue-history");
    await waitFor(() =>
      expect(
        within(history).queryByText(ANSWER_LINES.loading_history),
        "the history is still reading"
      ).toBeNull()
    );
    const control = await screen.findByRole("button", { name: addPriorityControlName("CORE-1") });
    await waitFor(() =>
      expect(addMenuControl(), "Advances has no value, but Details draws no Add").not.toBeNull()
    );
    expect(
      !history.contains(control) &&
        (control.compareDocumentPosition(history) & Node.DOCUMENT_POSITION_FOLLOWING) !== 0,
      "the history is not drawn after the control of Advances"
    ).toBe(true);
    const heading = history.querySelector("h2");
    if (heading === null) throw new Error("the history drew no heading");
    await act(async () => {
      await nextFrame();
    });

    visibility = spyOn(Element.prototype, "checkVisibility");
    const drawnName = document.createElement("span");
    await act(async () => {
      heading.append(drawnName);
      drawnName.setAttribute("aria-label", "A name the history drew");
      drawnName.setAttribute("class", "italic");
      drawnName.setAttribute("aria-hidden", "true");
    });
    await act(async () => drawnName.remove());
    expect(
      visibility,
      "a change inside the history alone read the controls Add reaches"
    ).not.toHaveBeenCalled();
    expect(addMenuControl(), "a change inside the history took Add away").not.toBeNull();

    await act(async () => control.setAttribute("aria-disabled", "true"));
    await waitFor(() =>
      expect(addMenuControl(), "Add lists Advances while its control refuses a press").toBeNull()
    );
    await act(async () => control.removeAttribute("aria-disabled"));
    await waitFor(() =>
      expect(
        addMenuControl(),
        "the control of Advances takes a press again, but Details draws no Add"
      ).not.toBeNull()
    );
    expect(
      visibility,
      "Add listed Advances again without asking whether its control is drawn"
    ).toHaveBeenCalled();
  } finally {
    unmount();
    visibility?.mockRestore();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

function renderDetailsDrawer(details: IssueDetails) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarginSlotProvider drawsSlot>
            <FollowingReaderActsProvider>
              <DetailsSlot issue={details} route={{ key: "CORE-1", kind: "issue" }} />
            </FollowingReaderActsProvider>
            <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
              <div data-testid="sheet-body">
                <MarginBody />
              </div>
            </aside>
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("Add lists no entry while the box between the panel and Details' aside is hidden, and lists it again once it is shown", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const view = renderDetailsDrawer(advancesOnly);
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "Add lists other than Advances"
    ).toEqual([PROPERTY_LABELS.advances]);
    await user.keyboard("{Escape}");
    const box = screen.getByTestId("sheet-body");
    expect(
      box.contains(addMenuControl()) && box.closest(`aside[${DETAILS_ATTRIBUTE}]`) !== null,
      "Add is not under the box in Details' aside"
    ).toBe(true);
    await act(async () => box.setAttribute("hidden", ""));
    await waitFor(() =>
      expect(
        addMenuControl(),
        "Add lists Advances while the box that holds the panel is hidden"
      ).toBeNull()
    );
    await act(async () => box.removeAttribute("hidden"));
    await waitFor(() =>
      expect(
        addMenuControl(),
        "the box that holds the panel is shown again, but Details draws no Add"
      ).not.toBeNull()
    );
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

test("Add lists the same entries while Details is closed as once it is open again", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const view = renderDetailsDrawer(advancesOnly);
  const listed = () =>
    screen.queryAllByRole("menuitem", { hidden: true }).map((entry) => entry.textContent);
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(listed(), "Add lists other than Advances").toEqual([PROPERTY_LABELS.advances]);
    const details = addMenuControl()?.closest<HTMLElement>(`aside[${DETAILS_ATTRIBUTE}]`);
    if (details == null) throw new Error("Add is not in Details' aside");
    await act(async () => {
      details.setAttribute("hidden", "");
      details.style.display = "none";
    });
    expect(listed(), "Add lists other entries while Details is closed").toEqual([
      PROPERTY_LABELS.advances,
    ]);
    await act(async () => {
      details.removeAttribute("hidden");
      details.style.removeProperty("display");
    });
    expect(listed(), "Add lists other entries once Details is open again").toEqual([
      PROPERTY_LABELS.advances,
    ]);
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

const parentAndAssigneeOnly: IssueDetails = {
  ...advancesOnly,
  advances: [{ id: "PRI-7", inherited: false }],
  assignee: null,
  parent: null,
};

async function drawAssigneeHeader(): Promise<() => Promise<void>> {
  const header = document.createElement("div");
  header.setAttribute("data-issue-header", "");
  const root = createRoot(header);
  try {
    await act(async () => {
      document.body.append(header);
      root.render(
        <QueryClientProvider client={detailsQueryClient()}>
          <NoTooltips>
            <AssigneeControl assignee={null} issueKey="CORE-1" variant="header" />
          </NoTooltips>
        </QueryClientProvider>
      );
    });
  } catch (error) {
    root.unmount();
    header.remove();
    throw error;
  }
  return async () => {
    await act(async () => {
      root.unmount();
      header.remove();
    });
  };
}

test("Add lists Assignee once a header drawn after it draws the assignee's control", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue(parentAndAssigneeOnly);
  const view = renderDetails();
  let removeHeader: (() => Promise<void>) | undefined;
  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    const add = await screen.findByRole("button", { name: CONTROL_LABELS.add });
    await user.click(add);
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "Add lists other than Parent while no header draws the assignee's control"
    ).toEqual([PROPERTY_LABELS.parent]);
    removeHeader = await drawAssigneeHeader();
    await waitFor(() =>
      expect(
        screen.getAllByRole("menuitem").map((entry) => entry.textContent),
        "Add lists no Assignee once the header draws the assignee's control"
      ).toEqual([PROPERTY_LABELS.parent, PROPERTY_LABELS.assignee])
    );
  } finally {
    view.unmount();
    await removeHeader?.();
    priorities.mockRestore();
    restore();
  }
});

function renderInShellDrawer(held: { drawer?: MarginDrawer }): () => void {
  function ShellDrawer(): ReactNode {
    const drawer = useMarginDrawerState("CORE-1");
    held.drawer = drawer;
    return (
      <MarginSlotProvider drawer={drawer}>
        <FollowingReaderActsProvider>
          <NoTooltips>
            <CachedIssue>
              {(details, state) => <Details issue={details} state={state} />}
            </CachedIssue>
          </NoTooltips>
        </FollowingReaderActsProvider>
      </MarginSlotProvider>
    );
  }
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={detailsQueryClient()}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <ShellDrawer />
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  act(() => held.drawer?.setOpen(true, "reader"));
  return view.unmount;
}

test("Add's Assignee closes an open Details, then opens the header's assignee list", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([
    { login: "alice" },
    { login: "bob" },
  ]);
  getIssue.mockResolvedValue(parentAndAssigneeOnly);
  const held: { drawer?: MarginDrawer } = {};
  const assignee = assigneeControlName("CORE-1");
  let removeHeader: (() => Promise<void>) | undefined;
  let unmount: (() => void) | undefined;
  try {
    removeHeader = await drawAssigneeHeader();
    unmount = renderInShellDrawer(held);
    expect(held.drawer?.open, "the reader's open drew no Details").toBe(true);
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "Add lists other than Parent and Assignee while the header draws the assignee's control"
    ).toEqual([PROPERTY_LABELS.parent, PROPERTY_LABELS.assignee]);
    await user.click(screen.getByRole("menuitem", { name: PROPERTY_LABELS.assignee }));
    expect(held.drawer?.open, "Add's Assignee left Details open over the header").toBe(false);
    act(() => held.drawer?.setOpen(true, "automatic"));
    expect(
      held.drawer?.open,
      "an opening of the page's own drew Details over the header again after Add's Assignee"
    ).toBe(false);
    await waitFor(() =>
      expect(
        screen.queryByRole("listbox", { name: `${assignee} options` }),
        "Add's Assignee opened no list of the header's assignee control"
      ).not.toBeNull()
    );
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: pickNamed(assignee) }),
        "the header's assignee trigger says its list is shut"
      ).toHaveAttribute("aria-expanded", "true")
    );
    await waitFor(() =>
      expect(
        screen.getByRole("combobox", { name: "Search people" }),
        "Add's Assignee put no focus in the assignee list's text box"
      ).toHaveFocus()
    );
    await waitFor(() =>
      expect(
        screen.queryByRole("option", { name: "bob" }),
        "the assignee list offers nobody who has signed in"
      ).not.toBeNull()
    );
  } finally {
    unmount?.();
    await removeHeader?.();
    listUsers.mockRestore();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("a reader who moves to another field before Add's Assignee reaches the header keeps the focus and the words typed there", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "alice" }]);
  getIssue.mockResolvedValue(parentAndAssigneeOnly);
  const assignee = assigneeControlName("CORE-1");
  const elsewhere = document.createElement("input");
  elsewhere.setAttribute("aria-label", "Elsewhere");
  let removeHeader: (() => Promise<void>) | undefined;
  let unmount: (() => void) | undefined;
  try {
    removeHeader = await drawAssigneeHeader();
    document.body.append(elsewhere);
    unmount = renderDetails(undefined, OPEN_DRAWER).unmount;
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    const frames = framesByHand();
    try {
      await user.click(screen.getByRole("menuitem", { name: PROPERTY_LABELS.assignee }));
      await user.click(elsewhere);
      await user.keyboard("ab");
      await frames.run();
      await frames.run();
    } finally {
      frames.restore();
    }
    expect(document.activeElement, "Add's frames took the focus from the other field").toBe(
      elsewhere
    );
    expect(elsewhere.value).toBe("ab");
    expect(
      screen.queryByRole("listbox", { name: `${assignee} options` }),
      "Add's frames opened the header's assignee list"
    ).toBeNull();
    expect(
      screen.getByRole("button", { name: pickNamed(assignee) }),
      "the header's assignee trigger says its list is open"
    ).toHaveAttribute("aria-expanded", "false");
  } finally {
    elsewhere.remove();
    unmount?.();
    await removeHeader?.();
    listUsers.mockRestore();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("Add lists Repository on an empty repository row and presses None, which opens the box", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const listProjects = spyOn(api, "listProjects").mockImplementation(
    () => new Promise(() => undefined)
  );
  getIssue.mockResolvedValue({
    ...issue,
    advances: [{ id: "PRI-7", inherited: false }],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    components: {
      mode: "inherit",
      ids: ["api"],
      unknown: [],
      reason: null,
      inherited_from: "CORE-2",
    },
    due_date: "2026-12-03",
    labels: ["bug"],
    parent: "CORE-2",
    route: "role:legion-controller-core",
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent(CONTROL_LABELS.none)
    );
    expect(listProjects).toHaveBeenCalled();
    const none = within(detailsRow(PROPERTY_LABELS.repository)).getByRole("button", {
      name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
    });
    expect(none, "the empty Repository row does not read None").toHaveTextContent(
      CONTROL_LABELS.none
    );
    expect(
      screen.queryByRole("combobox", { name: repoControlName("CORE-1") }),
      "the empty Repository row draws its box before None is pressed"
    ).not.toBeInTheDocument();
    await waitFor(() =>
      expect(
        screen.queryByRole("button", { name: CONTROL_LABELS.add }),
        "Repository has no value and its row draws None, but Details draws no Add"
      ).toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    const entry = await screen.findByRole("menuitem", { name: PROPERTY_LABELS.repository });
    expect(
      entry,
      "the add menu lists no Repository for the None the row draws"
    ).toBeInTheDocument();
    await user.click(entry);
    const box = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await waitFor(() =>
      expect(box, "the menu's Repository put no focus in the repository's box").toHaveFocus()
    );
    expect(none, "the menu's Repository left None drawn beside the box").not.toBeInTheDocument();
  } finally {
    unmount();
    listProjects.mockRestore();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("Add lists Repository on a row that inherits its repository and presses its text, which opens the box", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  getIssue.mockResolvedValue({
    ...advancesOnly,
    advances: [{ id: "PRI-7", inherited: false }],
    repo: null,
    resolved_repo: "acme/web",
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    const text = await within(detailsRow(PROPERTY_LABELS.repository)).findByRole("button", {
      name: repoTextControlName("CORE-1", { resolvedRepo: "acme/web", words: CONTROL_NAME_WORDS }),
    });
    expect(text, "the Repository row does not draw the repository it inherits").toHaveTextContent(
      "acme/web"
    );
    expect(
      screen.queryByRole("combobox", { name: repoControlName("CORE-1") }),
      "the Repository row draws its box before its text is pressed"
    ).not.toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "Add lists other than Repository for an issue that inherits its repository"
    ).toEqual([PROPERTY_LABELS.repository]);
    await user.click(screen.getByRole("menuitem", { name: PROPERTY_LABELS.repository }));
    const box = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await waitFor(() =>
      expect(box, "the menu's Repository put no focus in the repository's box").toHaveFocus()
    );
    expect(
      text,
      "the menu's Repository left the inherited repository drawn beside the box"
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

function dueDateTextName(day: string | null): string {
  return dueDateTextControlName("CORE-1", { dueDate: day, words: CONTROL_NAME_WORDS });
}

test("Development draws Due date directly before Blocked by", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, due_date: "2026-12-03" });
  const { unmount } = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.due_date, { selector: "[data-page-chrome]" });
    const row = detailsRow(PROPERTY_LABELS.due_date);
    expect(row.nextElementSibling, "Due date is not drawn directly before Blocked by").toBe(
      detailsRow(PROPERTY_LABELS.blocked_by)
    );
    expect(
      row.firstElementChild?.querySelector("svg"),
      "the Due date row draws no shape beside its name"
    ).not.toBeNull();
    expect(
      within(row).getByRole("button", { name: dueDateTextName("2026-12-03") })
    ).toHaveTextContent("2026-12-03");
  } finally {
    unmount();
    restore();
  }
});

test("Add lists Due date on an issue without one and presses None, which opens the box", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  getIssue.mockResolvedValue({
    ...advancesOnly,
    advances: [{ id: "PRI-7", inherited: false }],
    due_date: null,
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByRole("link", { name: "CORE-3" });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
    const none = within(detailsRow(PROPERTY_LABELS.due_date)).getByRole("button", {
      name: dueDateTextName(null),
    });
    expect(none, "the empty Due date row does not read None").toHaveTextContent(
      CONTROL_LABELS.none
    );
    expect(
      screen.queryByLabelText(dueDateControlName("CORE-1")),
      "the empty Due date row draws its box before None is pressed"
    ).not.toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.add }));
    expect(
      screen.getAllByRole("menuitem").map((entry) => entry.textContent),
      "Add lists other than Due date for an issue with a value for every other property"
    ).toEqual([PROPERTY_LABELS.due_date]);
    await user.click(screen.getByRole("menuitem", { name: PROPERTY_LABELS.due_date }));
    const box = await screen.findByLabelText(dueDateControlName("CORE-1"));
    await waitFor(() =>
      expect(box, "the menu's Due date put no focus in the date box").toHaveFocus()
    );
    expect(none, "the menu's Due date left None drawn beside the box").not.toBeInTheDocument();
  } finally {
    unmount();
    getReferences.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("a due date Dispatch refuses with DUE_DATE_INPUT is said in the page's words, without Retry", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const reason = 'due_date must be a day written YYYY-MM-DD (got "2026-12-10")';
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "DUE_DATE_INPUT", error: reason }))
  );
  const { unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: dueDateTextName(null) }));
    expect(await screen.findByLabelText(dueDateControlName("CORE-1"))).toHaveFocus();
    await user.paste("2026-12-10");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { due_date: "2026-12-10" }, keyedAttempt)
    );
    const row = detailsRow(PROPERTY_LABELS.due_date);
    const alert = await within(row).findByRole("alert");
    expect(alert.textContent, "the row does not say the page's sentence for the refusal").toBe(
      DUE_DATE_REFUSALS.input
    );
    expect(alert, "the refusal is not in the page's colour for what failed").toHaveClass(
      pageFailedText
    );
    expect(
      within(row).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the refusal offers a Retry Dispatch would refuse again"
    ).not.toBeInTheDocument();
    await waitFor(() =>
      expect(within(row).getByRole("button", { name: dueDateTextName(null) })).toHaveTextContent(
        CONTROL_LABELS.none
      )
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    restore();
  }
});

test("a closed issue's due date row offers no box and no Retry", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...closedIssue, due_date: "2026-12-03" });
  let view = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.due_date, { selector: "[data-page-chrome]" });
    const closedRow = detailsRow(PROPERTY_LABELS.due_date);
    expect(closedRow).toHaveTextContent("2026-12-03");
    expect(within(closedRow).queryByLabelText(dueDateControlName("CORE-1"))).toBeNull();
    expect(
      within(closedRow).queryByRole("button"),
      "a closed issue's Due date row draws a control"
    ).toBeNull();
    view.unmount();

    const reason = "CORE-1 is closed; reopen it first";
    const saving = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => saving.promise);
    getIssue.mockResolvedValue(issue);
    view = renderDetails();
    await user.click(await screen.findByRole("button", { name: dueDateTextName(null) }));
    await screen.findByLabelText(dueDateControlName("CORE-1"));
    await user.paste("2026-12-10");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { due_date: "2026-12-10" }, keyedAttempt)
    );

    drawIssue(getIssue, view.queryClient, closedIssue);
    saving.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: reason }));

    const row = detailsRow(PROPERTY_LABELS.due_date);
    await waitFor(() =>
      expect(
        within(row).queryByRole("alert")?.textContent,
        "the Due date row does not say why Dispatch refused the day"
      ).toBe(reason)
    );
    expect(
      within(row).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the refusal of a due date on a closed issue offers a Retry Dispatch would refuse again"
    ).not.toBeInTheDocument();
    expect(within(row).queryByLabelText(dueDateControlName("CORE-1"))).toBeNull();
  } finally {
    view.unmount();
    restore();
  }
});

function expectPageFailure(row: HTMLElement, alert: HTMLElement): void {
  expect(alert, "the failure is not in the page's colour for what failed").toHaveClass(
    pageFailedText
  );
  expect(
    offPageColours(PROPERTY_LABELS.repository, [row, ...row.querySelectorAll("*")]).offenders,
    "the row draws the failure in a colour that is not the page's"
  ).toEqual([]);
  expect(
    within(row).getByRole("button", { name: CONTROL_LABELS.retry }),
    "Retry is not drawn as the page's control"
  ).toHaveClass(pageHeaderControl);
}

test("a repository Dispatch refuses is said in the page's colours, with Retry", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const reason = 'repo must be "owner/name"';
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "INVALID_ISSUE", error: reason }))
  );
  const { unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
    await user.paste("acme/web");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/web" }, keyedAttempt)
    );
    const row = detailsRow(PROPERTY_LABELS.repository);
    const alert = await within(row).findByRole("alert");
    expectPageFailure(row, alert);
    expect(alert.textContent).toBe(reason);
    await user.click(within(row).getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(
      patchIssue.mock.calls.map(([, input]) => input),
      "Retry did not send the refused repository again"
    ).toEqual([{ repo: "acme/web" }, { repo: "acme/web" }]);
    await waitFor(() =>
      expect(
        within(row).queryByRole("alert"),
        "the refusal is still said after the repository landed"
      ).not.toBeInTheDocument()
    );
  } finally {
    unmount();
    restore();
  }
});

test("a close made elsewhere that takes the refused repository's Retry leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "repository refused" }))
  );
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
    await user.paste("acme/web");
    await user.keyboard("{Enter}");
    const row = detailsRow(PROPERTY_LABELS.repository);
    await within(row).findByRole("alert");
    const retry = within(row).getByRole("button", { name: CONTROL_LABELS.retry });
    act(() => retry.focus());

    drawIssue(getIssue, queryClient, closedIssue);
    await waitFor(() =>
      expect(retry, "the close left the refused write's Retry").not.toBeInTheDocument()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "a close elsewhere took the refused write's Retry, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("a refused repository's Retry hands the focus to the row's box as its line goes", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "repository refused" }))
  );
  const { unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
    await user.paste("acme/web");
    await user.keyboard("{Enter}");
    const row = detailsRow(PROPERTY_LABELS.repository);
    await within(row).findByRole("alert");
    const retry = within(row).getByRole("button", { name: CONTROL_LABELS.retry });

    const retried = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(
        within(row).queryByRole("alert"),
        "the refusal is still said while the pick is sent again"
      ).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "the refusal's line went, and the focus fell to the page rather than to the row's box"
    ).toBe(within(row).getByRole("combobox", { name: repoControlName("CORE-1") }));

    const landed = { ...issue, repo: "acme/web", resolved_repo: "acme/web" };
    getIssue.mockResolvedValue(landed);
    await act(async () => retried.resolve(narrowIssue(landed)));
    await waitFor(() =>
      expect(
        within(row).queryByRole("combobox", { name: repoControlName("CORE-1") }),
        "the row still draws its box after the repository landed"
      ).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "the repository landed, and the focus fell to the page rather than to the row's control"
    ).toBe(
      within(row).getByRole("button", {
        name: repoTextControlName("CORE-1", {
          resolvedRepo: "acme/web",
          words: CONTROL_NAME_WORDS,
        }),
      })
    );
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("a repository refused because the issue closed is said without Retry", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const reason = "CORE-1 is closed; reopen it first";
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
    await user.paste("acme/web");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/web" }, keyedAttempt)
    );

    drawIssue(getIssue, queryClient, closedIssue);
    saving.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: reason }));

    const row = detailsRow(PROPERTY_LABELS.repository);
    await waitFor(() =>
      expect(
        within(row).queryByRole("alert")?.textContent,
        "the Repository row does not say why Dispatch refused the repository"
      ).toBe(reason)
    );
    expect(
      within(row).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the refusal of a repository on a closed issue offers a Retry Dispatch would refuse again"
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("a stopped repository pick offers its Retry while the issue is open, and says it is closed once it is", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(
      await screen.findByRole("button", {
        name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      })
    );
    await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
    await user.paste("acme/web");
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await stopTheLateWrite(queryClient);
    const row = detailsRow(PROPERTY_LABELS.repository);
    expect(within(row).getByRole("alert").textContent).toBe(
      stoppedWriteNote("the repository of CORE-1", "saved", {
        method: "PATCH",
        stopped: new SendStoppedError(),
      })
    );
    expect(within(row).queryByRole("button", { name: CONTROL_LABELS.retry })).not.toBeNull();

    drawIssue(getIssue, queryClient, closedIssue);
    expect(
      within(row).getByRole("alert").textContent,
      "the stopped pick's line on a closed issue offers a Retry the row does not draw"
    ).toBe(
      stoppedWriteNote("the repository of CORE-1", "saved", {
        anew: "The issue is closed, so the repository cannot be saved again.",
      })
    );
    expect(within(row).queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
  } finally {
    realClock();
    unmount();
    restore();
  }
});

function OtherWrites({ issue: details }: { issue: IssueDetails }): ReactNode {
  const writes: IssueHeaderWrites = useIssueHeaderWrites(
    details,
    stateForIssue(undefined, details.key)
  );
  return (
    <button
      onClick={() =>
        writes.updateIssue.mutate({ input: { status: "in_progress" }, issueKey: details.key })
      }
      type="button"
    >
      Start it from the header
    </button>
  );
}

test("Details' Status reads the status another caller of the writes is saving", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { unmount } = renderDetails((details) => <OtherWrites issue={details} />);

  try {
    await screen.findByText(PROPERTY_LABELS.status, { selector: "[data-page-chrome]" });
    expect(detailsRow(PROPERTY_LABELS.status)).toHaveTextContent(issueStatusWord("todo"));
    await user.click(screen.getByRole("button", { name: "Start it from the header" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(
        detailsRow(PROPERTY_LABELS.status),
        "Details' Status kept the saved status while the header's write of another was out"
      ).toHaveTextContent(issueStatusWord("in_progress"))
    );

    saving.resolve(narrowIssue({ ...issue, status: "in_progress" }));
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.status)).toHaveTextContent(issueStatusWord("in_progress"))
    );
  } finally {
    unmount();
    restore();
  }
});

function RetitleThenStart({ issue: details }: { issue: IssueDetails }): ReactNode {
  const writes = useIssueHeaderWrites(details, stateForIssue(undefined, details.key));
  return (
    <>
      <button
        onClick={() => {
          writes.drafts.writeTitle("Review the spec again");
          writes.drafts.requestTitleSubmit();
        }}
        type="button"
      >
        Retitle it from the header
      </button>
      <button onClick={() => writes.pickStatus("in_progress")} type="button">
        Start it from the header
      </button>
    </>
  );
}

test("Details' Status reads a status picked behind another write", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const retitling = Promise.withResolvers<Issue>();
  patchIssue
    .mockImplementationOnce(() => retitling.promise)
    .mockImplementationOnce(async () =>
      narrowIssue({ ...issue, status: "in_progress", title: "Review the spec again" })
    );
  const { queryClient, unmount } = renderDetails((details) => <RetitleThenStart issue={details} />);

  try {
    await screen.findByText(PROPERTY_LABELS.status, { selector: "[data-page-chrome]" });
    expect(detailsRow(PROPERTY_LABELS.status)).toHaveTextContent(issueStatusWord("todo"));
    await user.click(screen.getByRole("button", { name: "Retitle it from the header" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { title: "Review the spec again" },
        keyedAttempt
      )
    );

    await user.click(screen.getByRole("button", { name: "Start it from the header" }));
    await waitFor(() =>
      expect(
        detailsRow(PROPERTY_LABELS.status),
        "Details' Status kept the saved status while a pick held behind the header's title stood"
      ).toHaveTextContent(issueStatusWord("in_progress"))
    );
    expect(
      patchIssue,
      "the pick went out while the title write before it was out"
    ).toHaveBeenCalledTimes(1);

    retitling.resolve(narrowIssue({ ...issue, title: "Review the spec again" }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(
      patchIssue.mock.calls.map(([, input]) => input),
      "the held status did not go out after the title write it was held behind"
    ).toEqual([{ title: "Review the spec again" }, { status: "in_progress" }]);

    await waitFor(() => {
      expect(queryClient.isMutating()).toBe(0);
      expect(queryClient.getQueryData(issueQuery("CORE-1").queryKey)?.status).toBe("in_progress");
    });
    expect(detailsRow(PROPERTY_LABELS.status)).toHaveTextContent(issueStatusWord("in_progress"));
    expect(patchIssue, "the held status was sent more than once").toHaveBeenCalledTimes(2);
  } finally {
    unmount();
    restore();
  }
});

function MarginBody(): ReactNode {
  return (
    <FilledMarginSlot fill={useMarginSlotFill()}>
      <p>A thread anchored in the document</p>
    </FilledMarginSlot>
  );
}

function DocumentEditor(): ReactNode {
  const { registerDocument } = useMargin();
  return (
    <>
      <button
        onClick={() => registerDocument({ artifactId: "artifact-1" } as unknown as DocumentBridge)}
        type="button"
      >
        Open the document
      </button>
      <button onClick={() => registerDocument(undefined)} type="button">
        Close the document
      </button>
    </>
  );
}

test("the margin's own cards are drawn only while a document's editor is on the page", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarginSlotProvider drawsSlot>
            <FollowingReaderActsProvider>
              <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
            </FollowingReaderActsProvider>
            <MarginBody />
            <DocumentEditor />
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const development = await screen.findByRole("button", {
      name: MARGIN_SECTION_NAMES.development,
    });
    expect(
      screen.queryByText("A thread anchored in the document"),
      "Details draws a card of the margin with no document's editor on the page"
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Open the document" }));
    const card = await screen.findByText("A thread anchored in the document");
    expect(
      card.compareDocumentPosition(development) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the margin's own cards are not above Details' sections"
    ).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Close the document" }));
    await waitFor(() =>
      expect(screen.queryByText("A thread anchored in the document")).not.toBeInTheDocument()
    );
    expect(
      screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development }),
      "the panel was drawn again when the margin's cards went"
    ).toBe(development);
  } finally {
    view.unmount();
    restore();
  }
});

test("Details keeps its parent editor through a preset switch and drawer close while cache and document context stay live", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const references = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const client = detailsQueryClient();
  function Drawer(): ReactNode {
    const { pathname, search } = useLocation();
    const route = parseIssuePath(pathname, search);
    const details = useQuery(issueQuery(issue.key)).data;
    const [open, setOpen] = useState(true);
    if (route === undefined || details === undefined) return null;
    return (
      <MarginSlotProvider
        drawer={{ closedByReader: () => false, open, setOpen, setPage: () => {} }}
        drawsSlot
      >
        <DetailsSlot issue={details} route={route} />
        <button onClick={() => setOpen((held) => !held)} type="button">
          Toggle Details
        </button>
        <aside hidden={!open} {...{ [DETAILS_ATTRIBUTE]: "" }}>
          <MarginBody />
        </aside>
        <DocumentEditor />
      </MarginSlotProvider>
    );
  }
  const view = renderAtBrowserEntry(
    "/issues/CORE-1/plan",
    <AppProviders client={client}>
      <Drawer />
    </AppProviders>
  );
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.set_parent }));
    const editor = await screen.findByLabelText(PROPERTY_LABELS.parent);
    await user.type(editor, "CORE-9");
    view.follow("/issues/CORE-1/spec");
    expect(screen.getByLabelText(PROPERTY_LABELS.parent)).toHaveValue("CORE-9");

    await user.click(screen.getByRole("button", { name: "Toggle Details" }));
    expect(screen.queryByRole("textbox", { name: PROPERTY_LABELS.parent })).toBeNull();
    drawIssue(getIssue, client, { ...issue, due_date: "2026-12-03" });
    await user.click(screen.getByRole("button", { name: "Toggle Details" }));
    expect(await screen.findByLabelText(PROPERTY_LABELS.parent)).toHaveValue("CORE-9");
    await within(detailsRow(PROPERTY_LABELS.due_date)).findByText("2026-12-03");

    await user.click(screen.getByRole("button", { name: "Open the document" }));
    await screen.findByText("A thread anchored in the document");
    expect(screen.getByLabelText(PROPERTY_LABELS.parent)).toHaveValue("CORE-9");
    await user.click(screen.getByRole("button", { name: "Close the document" }));
    await waitFor(() =>
      expect(screen.queryByText("A thread anchored in the document")).not.toBeInTheDocument()
    );
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { parent: "CORE-9" }, keyedAttempt)
    );
    await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", { name: "CORE-9" });
  } finally {
    view.unmount();
    references.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("a request for the Labels row opens a closed Development in the drawer that holds the panel", async () => {
  const { restore } = stubIssueApi();
  const kept = userPreferenceStorageKey("alice", "issue.margin-sections");
  window.localStorage.setItem(kept, "development");
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <MarginSlotProvider drawsSlot>
            <FollowingReaderActsProvider>
              <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
            </FollowingReaderActsProvider>
            <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
              <MarginBody />
            </aside>
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const development = await screen.findByRole("button", {
      name: MARGIN_SECTION_NAMES.development,
    });
    await waitFor(() => expect(development).toHaveAttribute("aria-expanded", "false"));
    const drawer = development.closest(`aside[${DETAILS_ATTRIBUTE}]`);
    expect(drawer, "the panel is not in the drawer's aside").not.toBeNull();
    const request = (row: DetailsRow) =>
      act(() => {
        drawer?.dispatchEvent(new CustomEvent(DETAILS_ROW_REQUEST_EVENT, { detail: row }));
      });

    request("labels");
    expect(development, "a request for the Labels row left Development closed").toHaveAttribute(
      "aria-expanded",
      "true"
    );
    expect(
      document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="labels"]`),
      "Development opened without its Labels row"
    ).not.toBeNull();
    expect(window.localStorage.getItem(kept), "the reader's kept choice did not follow").toBe("");

    request("labels");
    expect(development, "a request for a row of an open Development closed it").toHaveAttribute(
      "aria-expanded",
      "true"
    );
  } finally {
    view.unmount();
    restore();
    window.localStorage.removeItem(kept);
  }
});

test("the Labels row of an issue with no label draws its name one time", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const row = await waitFor(() => rowAt("labels"));
    expect(row).toHaveTextContent(CONTROL_LABELS.none);
    const control = within(row).getByRole("button", {
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    expect(control, "the Labels row of an issue with no label draws no Edit labels").toBeEnabled();
    expect(control, "the Labels row's control is busy, and takes no press").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(
      (row.textContent ?? "").split(PROPERTY_LABELS.labels).length - 1,
      "the Labels row draws its name two times on an issue with no label"
    ).toBe(1);
  } finally {
    unmount();
    restore();
  }
});

function IssueKeys(): null {
  useKeymapScope("issue");
  return null;
}

function renderWithKeys(details: IssueDetails) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueKeys />
          <MarginProvider>
            <MarginSlotProvider drawsSlot>
              <FollowingReaderActsProvider>
                <DetailsSlot issue={details} route={{ key: "CORE-1", kind: "issue" }} />
              </FollowingReaderActsProvider>
              <MarginBody />
            </MarginSlotProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function labelsKey(): boolean | undefined {
  return appKeymap.describe().find((entry) => entry.id === "labels")?.enabled;
}

test("on an issue with no label, the Add menu's Labels and the key l reach the labels control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const view = renderWithKeys(issue);

  try {
    const control = within(await waitFor(() => rowAt("labels"))).getByRole("button", {
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    expect(control).toHaveAttribute("aria-expanded", "false");

    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.labels }));
    await waitFor(() =>
      expect(control, "the add menu's Labels did not open the labels control").toHaveAttribute(
        "aria-expanded",
        "true"
      )
    );
    await user.keyboard("{Escape}");
    await waitFor(() => expect(control).toHaveAttribute("aria-expanded", "false"));

    await user.keyboard("l");
    await waitFor(() =>
      expect(control, "l did not open the labels control").toHaveAttribute("aria-expanded", "true")
    );
  } finally {
    view.unmount();
    listIssues.mockRestore();
    restore();
  }
});

test("while the labels are saving, the key l is off, and on again once the save lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
  const labelled: IssueDetails = { ...issue, labels: ["bug"] };
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const view = renderWithKeys(labelled);
  const savingName = labelsControlName("CORE-1", {
    labels: [],
    saving: true,
    words: CONTROL_NAME_WORDS,
  });

  try {
    const row = await waitFor(() => rowAt("labels"));
    await user.click(
      within(row).getByRole("button", {
        name: labelsControlName("CORE-1", {
          labels: ["bug"],
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      })
    );
    await user.click(await screen.findByRole("option", { name: "bug" }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    expect(
      await within(row).findByRole("button", { name: savingName }),
      "the labels control is not named for its save while the save is out"
    ).toBeInTheDocument();
    expect(
      labelsKey(),
      "l is enabled while the labels control it presses is busy with the save"
    ).toBe(false);

    saving.resolve(narrowIssue({ ...labelled, labels: [] }));
    await waitFor(() =>
      expect(within(row).queryByRole("button", { name: savingName })).not.toBeInTheDocument()
    );
    expect(labelsKey(), "l is not on again once the labels' save has landed").toBe(true);
  } finally {
    view.unmount();
    listIssues.mockRestore();
    restore();
  }
});

test("with Details closed, l is on for the labels control, and off while its row inside Details is hidden or inert", async () => {
  const { restore } = stubIssueApi();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueKeys />
          <MarginProvider>
            <MarginSlotProvider drawsSlot>
              <FollowingReaderActsProvider>
                <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
              </FollowingReaderActsProvider>
              {}
              <aside hidden style={{ display: "none" }} {...{ [DETAILS_ATTRIBUTE]: "" }}>
                <MarginBody />
              </aside>
            </MarginSlotProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const row = await waitFor(() => rowAt("labels"));
    expect(
      row.closest(`aside[${DETAILS_ATTRIBUTE}]`),
      "the Labels row is not in the closed drawer"
    ).toHaveAttribute("hidden");
    const control = row.querySelector(
      `button[aria-label="${labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS })}"]`
    );
    expect(control, "the Labels row draws no enabled labels control").toBeEnabled();
    expect(control, "the Labels row's control is busy, and takes no press").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(labelsKey(), "l is off while Details is closed, though it opens Details first").toBe(
      true
    );
    for (const attribute of ["hidden", "inert"]) {
      row.setAttribute(attribute, "");
      expect(labelsKey(), `l is on while the Labels row inside Details is ${attribute}`).toBe(
        false
      );
      row.removeAttribute(attribute);
      expect(labelsKey(), `l is not on again once the Labels row is no longer ${attribute}`).toBe(
        true
      );
    }
  } finally {
    view.unmount();
    restore();
  }
});

test("with Development closed, l is off, and on again once Development opens", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const view = renderWithKeys(issue);

  try {
    await waitFor(() => rowAt("labels"));
    expect(labelsKey(), "l is off while Development is open").toBe(true);
    const development = screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development });
    await user.click(development);
    expect(development).toHaveAttribute("aria-expanded", "false");
    expect(labelsKey(), "l is on while Development is closed").toBe(false);
    await user.click(development);
    expect(labelsKey(), "l is not on again once Development opens").toBe(true);
  } finally {
    view.unmount();
    restore();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.margin-sections"));
  }
});

const architectureSource: ArchitectureSource = {
  branch: "main",
  components: 1,
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  enabled: true,
  last_commit: "3be61df5be90",
  last_error: null,
  last_sync_at: "2026-09-17T00:00:00Z",
  project: "CORE",
  repo: "legion/legion",
};

test("on an issue with no component, the Add menu's Components reaches the picker", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
    architectureSource,
  ]);
  const tree = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const { unmount } = renderDetails();

  try {
    const picker = await screen.findByRole("button", {
      name: componentsControlName("CORE-1", {
        components: issue.components,
        saving: false,
        words: CONTROL_NAME_WORDS,
      }),
    });
    expect(picker).toHaveAttribute("aria-expanded", "false");

    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.add }));
    await user.click(await screen.findByRole("menuitem", { name: PROPERTY_LABELS.components }));
    await waitFor(() =>
      expect(picker, "the add menu's Components did not open the picker").toHaveAttribute(
        "aria-expanded",
        "true"
      )
    );
  } finally {
    unmount();
    tree.mockRestore();
    sources.mockRestore();
    restore();
  }
});

test("a sources read that takes the open components picker away leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
    architectureSource,
  ]);
  const tree = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const { queryClient, unmount } = renderDetails();

  try {
    const picker = await screen.findByRole("button", {
      name: componentsControlName("CORE-1", {
        components: issue.components,
        saving: false,
        words: CONTROL_NAME_WORDS,
      }),
    });
    await user.click(picker);
    await screen.findByRole("option", { name: "dispatch-server · Dispatch server" });
    expect(screen.getByRole("combobox", { name: "Search components" })).toHaveFocus();

    sources.mockResolvedValue([]);
    await act(() => queryClient.refetchQueries({ queryKey: ["architecture-sources"] }));
    expect(picker, "the sources read left the picker on the page").not.toBeInTheDocument();
    expect(screen.queryByRole("listbox"), "the picker left its popover open").toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "the popover went with its trigger, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    tree.mockRestore();
    sources.mockRestore();
    restore();
  }
});

test("the Parent row's first control is its marked opener, which opens the parent's editor, before the parent's link", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();

  try {
    const empty = renderDetails();
    await screen.findByText(PROPERTY_LABELS.parent, { selector: "[data-page-chrome]" });
    const none = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="parent"]`);
    expect(firstUsableIn(none)).toHaveTextContent(CONTROL_LABELS.set_parent);
    expect(firstUsableIn(none)).toHaveAttribute(
      DETAILS_OPENER_ATTRIBUTE,
      detailsOpener[DETAILS_OPENER_ATTRIBUTE]
    );
    expect(none).toHaveTextContent(CONTROL_LABELS.none);
    empty.unmount();

    getIssue.mockResolvedValue({ ...issue, parent: "CORE-2" });
    const { unmount } = renderDetails();
    const link = await screen.findByRole("link", { name: "CORE-2" });
    const row = link.closest(`[${DETAILS_ROW_ATTRIBUTE}="parent"]`);
    expect(row, "the parent's link is outside the Parent row").not.toBeNull();
    const control = firstUsableIn(row);
    expect(control).toHaveTextContent(CONTROL_LABELS.edit_parent);
    expect(control).toHaveAttribute(
      DETAILS_OPENER_ATTRIBUTE,
      detailsOpener[DETAILS_OPENER_ATTRIBUTE]
    );
    expect(
      (control?.compareDocumentPosition(link) ?? 0) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the parent's link stands before the control that edits it"
    ).toBeTruthy();

    await user.click(control as HTMLElement);
    const box = await screen.findByLabelText(PROPERTY_LABELS.parent);
    await waitFor(() => expect(box, "the parent's editor took no focus").toHaveFocus());
    unmount();
  } finally {
    restore();
  }
});

function PageAddress(): ReactNode {
  return <output data-testid="page-address">{useLocation().pathname}</output>;
}

function renderPressAt(row: DetailsRow) {
  const { unmount } = renderDetails(() => (
    <>
      <Opener press row={row} />
      <PageAddress />
    </>
  ));
  return {
    press: (user: UserEvent) => user.click(screen.getByRole("button", { name: `Press at ${row}` })),
    stayed: () =>
      expect(
        screen.getByTestId("page-address").textContent,
        `a press at the ${row} row left the issue`
      ).toBe("/issues/CORE-1"),
    unmount,
  };
}

function clicksIn(row: DetailsRow): string[] {
  const clicked: string[] = [];
  rowAt(row).addEventListener(
    "click",
    (event) => {
      if (event.target instanceof Element) clicked.push(event.target.textContent ?? "");
    },
    true
  );
  return clicked;
}

const EDITOR_ROWS = [
  { details: issue, opener: CONTROL_LABELS.set_parent, row: "parent" },
  { details: { ...issue, parent: "CORE-2" }, opener: CONTROL_LABELS.edit_parent, row: "parent" },
  { details: issue, opener: "Messages default to no route", row: "route" },
] as const;

test("a press at the Parent or route row with its editor open puts the focus in the editor's box and presses nothing", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();

  try {
    for (const { details, opener, row } of EDITOR_ROWS) {
      getIssue.mockResolvedValue(details);
      const { press, stayed, unmount } = renderPressAt(row);
      try {
        await user.click(await screen.findByRole("button", { name: opener }));
        const box = await screen.findByLabelText(PROPERTY_LABELS[row]);
        await waitFor(() => expect(box, `the ${row}'s editor took no focus`).toHaveFocus());
        const clicked = clicksIn(row);
        await press(user);
        await waitFor(() =>
          expect(
            box,
            `the press at ${row} (parent ${details.parent}) put no focus in the open editor's box`
          ).toHaveFocus()
        );
        expect(clicked, `a press at the ${row} row clicked a control of the row`).toEqual([]);
        stayed();
      } finally {
        unmount();
      }
    }
  } finally {
    restore();
  }
});

test("a press at the Parent or route row with its editor shut opens the editor, with the focus in its box", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();

  try {
    for (const { details, opener, row } of EDITOR_ROWS) {
      getIssue.mockResolvedValue(details);
      const { press, stayed, unmount } = renderPressAt(row);
      try {
        await screen.findByRole("button", { name: opener });
        await press(user);
        await waitFor(() =>
          expect(
            document.activeElement,
            `the press at ${row} (parent ${details.parent}) put no focus in a new editor's box`
          ).toBe(screen.queryByLabelText(PROPERTY_LABELS[row]))
        );
        stayed();
      } finally {
        unmount();
      }
    }
  } finally {
    restore();
  }
});

test("a press at a closed issue's Parent row, which draws no opener, presses nothing", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...closedIssue, parent: "CORE-2" });
  const { press, stayed, unmount } = renderPressAt("parent");

  try {
    const link = await screen.findByRole("link", { name: "CORE-2" });
    expect(firstUsableIn(rowAt("parent")), "the parent's link takes no press").toBe(link);
    expect(
      rowAt("parent").querySelector(`[${DETAILS_OPENER_ATTRIBUTE}]`),
      "the closed issue's Parent row draws an opener"
    ).toBeNull();
    const clicked = clicksIn("parent");
    await press(user);
    await act(async () => {
      await nextFrame();
      await nextFrame();
    });
    expect(clicked, "a press at the closed issue's Parent row clicked a control of it").toEqual([]);
    stayed();
  } finally {
    unmount();
    restore();
  }
});

test("Details saves a parent from the Parent row's editor", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.parent, { selector: "[data-page-chrome]" });
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: CONTROL_LABELS.set_parent,
      })
    );
    await waitFor(() =>
      expect(
        screen.queryAllByLabelText(PROPERTY_LABELS.parent),
        "the Parent row's control opened no editor"
      ).toHaveLength(1)
    );
    await user.click(screen.getByLabelText(PROPERTY_LABELS.parent));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: "CORE-9" }, keyedAttempt)
    );
    const link = await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", {
      name: "CORE-9",
    });
    expect(link).toHaveAttribute("href", "/issues/CORE-9");
  } finally {
    unmount();
    restore();
  }
});

test("Details clears the parent with an empty editor save", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, parent: "CORE-9" });
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("link", { name: "CORE-9" });
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: CONTROL_LABELS.edit_parent,
      })
    );
    const parent = (await screen.findByLabelText(PROPERTY_LABELS.parent)) as HTMLInputElement;
    expect(parent.value).toBe("CORE-9");
    await user.clear(parent);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));

    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: null }, keyedAttempt)
    );
    await waitFor(() =>
      expect(
        detailsRow(PROPERTY_LABELS.parent).querySelector(`[${DETAILS_OPENER_ATTRIBUTE}]`),
        "the Parent row still offers to edit a parent the issue no longer has"
      ).toHaveTextContent(CONTROL_LABELS.set_parent)
    );
    expect(screen.queryByRole("link", { name: "CORE-9" })).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("a parent Dispatch refuses is said in the Parent row with Dispatch's reason", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const reason = "would create a cycle: CORE-1 → CORE-9 → CORE-1";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(409, { code: "PARENT_INPUT", error: reason }))
  );
  const { unmount } = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.parent, { selector: "[data-page-chrome]" });
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: CONTROL_LABELS.set_parent,
      })
    );
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));

    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await waitFor(() =>
      expect(
        detailsRow(PROPERTY_LABELS.parent).querySelector(`#${PARENT_ERROR_ID}`)?.textContent,
        "the Parent row does not say why Dispatch refused the parent"
      ).toBe(reason)
    );
    expect(
      within(detailsRow(PROPERTY_LABELS.parent)).queryByRole("alert")?.textContent,
      "the Parent row does not announce why Dispatch refused the parent"
    ).toBe(reason);
    expect(screen.queryByText("Could not update this issue.")).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("a stopped parent save says it can be saved anew while the issue is open, and that it is closed once it is", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await screen.findByText(PROPERTY_LABELS.parent, { selector: "[data-page-chrome]" });
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: CONTROL_LABELS.set_parent,
      })
    );
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
    await user.paste("CORE-9");
    jest.useFakeTimers();
    await userOnFakeClock().click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));
    await stopTheLateWrite(queryClient);
    const line = () =>
      detailsRow(PROPERTY_LABELS.parent).querySelector(`#${PARENT_ERROR_ID}`)?.textContent;
    expect(line()).toBe(
      stoppedWriteNote("the new parent", "saved", {
        anew: "Saving it again sends it as a new write.",
      })
    );

    drawIssue(getIssue, queryClient, closedIssue);
    expect(
      line(),
      "the stopped save's line on a closed issue offers a save the row does not draw"
    ).toBe(
      stoppedWriteNote("the new parent", "saved", {
        anew: "The issue is closed, so the parent cannot be saved again.",
      })
    );
  } finally {
    realClock();
    unmount();
    restore();
  }
});

test("a route Dispatch refuses is said in the Messages go to row with Dispatch's reason and Retry", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  const reason = "invalid route";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: reason }))
  );
  const { unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledWith("CORE-1", { route }, keyedAttempt));

    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert")?.textContent,
        "the Messages go to row does not say why Dispatch refused the route"
      ).toBe(reason)
    );
    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.retry }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(
      patchIssue.mock.calls.map(([, input]) => input),
      "Retry did not send the refused route again"
    ).toEqual([{ route }, { route }]);
    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert"),
        "the refusal is still said after the route landed"
      ).not.toBeInTheDocument()
    );
  } finally {
    unmount();
    restore();
  }
});

test("a route save the reader stopped says in its row that it may have been saved, not that it failed, and that the issue is closed once it is", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    jest.useFakeTimers();
    await userOnFakeClock().click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await stopTheLateWrite(queryClient);
    expect(within(rowAt("route")).getByRole("alert").textContent).toBe(
      stoppedWriteNote("this change to the issue", "saved", {
        anew: "Retry sends what the field holds now as a new write.",
      })
    );
    expect(
      within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the sentence names a Retry the row does not offer"
    ).not.toBeNull();

    drawIssue(getIssue, queryClient, closedIssue);
    expect(
      within(rowAt("route")).getByRole("alert").textContent,
      "the stopped save's line on a closed issue names a Retry the row does not draw"
    ).toBe(
      stoppedWriteNote("this change to the issue", "saved", {
        anew: "The issue is closed, so the route cannot be saved again.",
      })
    );
    expect(within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
  } finally {
    realClock();
    unmount();
    restore();
  }
});

test("the refused route's Retry keeps the focus while the save is out and refused again, and hands it to the row's control once the route lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: "invalid route" }))
  );
  const { unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();
  const retryOfRoute = () =>
    within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry });

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() =>
      expect(within(rowAt("route")).queryByRole("alert")?.textContent).toBe("invalid route")
    );
    const refused = within(rowAt("route")).getByRole("alert");
    const retry = retryOfRoute();
    if (retry === null) throw new Error("the refused route offers no Retry");

    const retried = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    expect(
      retryOfRoute(),
      "the line and its Retry went while the route they sent again is out"
    ).toBe(retry);
    expect(
      document.activeElement,
      "Retry lost the focus while the route it sent again is out"
    ).toBe(retry);
    await waitFor(() =>
      expect(
        retry,
        "Retry does not refuse a press while the route it sent again is out"
      ).toHaveAttribute("aria-disabled", "true")
    );
    expect(document.activeElement, "Retry lost the focus once it refused a press").toBe(retry);
    await user.keyboard("{Enter}");
    expect(patchIssue, "a press of Retry while its save is out sent another").toHaveBeenCalledTimes(
      2
    );

    const reason = "no session holds role:legion-controller-core";
    await act(async () =>
      retried.reject(new ApiError(400, { code: "ROUTE_INVALID", error: reason }))
    );
    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert")?.textContent,
        "the row does not say why Dispatch refused the route again"
      ).toBe(reason)
    );
    expect(
      within(rowAt("route")).getByRole("alert"),
      "the second refusal was not drawn afresh, so a screen reader would not say it"
    ).not.toBe(refused);
    expect(retryOfRoute(), "the line came back with another Retry").toBe(retry);
    expect(
      document.activeElement,
      "Retry lost the focus when Dispatch refused the route again"
    ).toBe(retry);
    expect(
      retry,
      "Retry still refuses a press after Dispatch refused the route again"
    ).not.toHaveAttribute("aria-disabled", "true");

    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(3));
    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert"),
        "the refusal is still said after the route landed"
      ).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "the route landed, and the focus fell to the page rather than to the row's control"
    ).toBe(within(rowAt("route")).getByRole("button", { name: `Messages default to ${route}` }));
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("a close made elsewhere that takes the refused route's Retry while its route is out leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: "invalid route" }))
  );
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste("role:legion-controller-core");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() =>
      expect(within(rowAt("route")).queryByRole("alert")?.textContent).toBe("invalid route")
    );
    const retry = within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.retry });

    patchIssue.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));

    drawIssue(getIssue, queryClient, closedIssue);
    await waitFor(() =>
      expect(retry, "the close left the route's Retry on the page").not.toBeInTheDocument()
    );
    expect(
      within(rowAt("route")).queryByRole("alert"),
      "the line went with its Retry while the route it sent is out"
    ).not.toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "a close elsewhere took the Retry while its route was out, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("the refused route's line taken away by the route set elsewhere while its Retry's route is out hands its focus to the row's control", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: "invalid route" }))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() =>
      expect(within(rowAt("route")).queryByRole("alert")?.textContent).toBe("invalid route")
    );
    const retry = within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.retry });

    patchIssue.mockImplementationOnce(() => new Promise(() => undefined));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2));

    drawIssue(getIssue, queryClient, { ...issue, route });
    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert"),
        "the issue holds the route, but the row still says it was refused"
      ).toBeNull()
    );
    await settleFocus();
    expect(
      document.activeElement,
      "the route set elsewhere took the line while its Retry's route was out, and the focus fell to the page rather than to the row's control"
    ).toBe(within(rowAt("route")).getByRole("button", { name: `Messages default to ${route}` }));
  } finally {
    unmount();
    restore();
  }
});

test("a refused route is said only while the draft still holds it", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: "invalid route" }))
  );
  const { unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() =>
      expect(within(rowAt("route")).queryByRole("alert")?.textContent).toBe("invalid route")
    );

    await user.click(
      within(rowAt("route")).getByRole("button", { name: `Messages default to ${route}` })
    );
    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      within(rowAt("route")).queryByRole("button", { name: "Messages default to no route" }),
      "Cancel did not put the saved route back"
    ).toBeInTheDocument();
    expect(
      within(rowAt("route")).queryByRole("alert"),
      "the row still says the refusal of a route the reader left, with a Retry that sends nothing"
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

test("a route refused because the issue closed is said without Retry, and the row names the saved route", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const saved = "role:legion-controller-core";
  const refused = "role:legion-reviewer";
  const reason = "CORE-1 is closed; reopen it first";
  getIssue.mockResolvedValue({ ...issue, route: saved });
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: `Messages default to ${saved}` }));
    await user.clear(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(refused);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { route: refused }, keyedAttempt)
    );

    drawIssue(getIssue, queryClient, { ...closedIssue, route: saved });
    saving.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: reason }));

    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert")?.textContent,
        "the Messages go to row does not say why Dispatch refused the route"
      ).toBe(reason)
    );
    expect(
      within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the refusal of a route on a closed issue offers a Retry that sends nothing"
    ).not.toBeInTheDocument();
    expect(
      within(rowAt("route"))
        .getByRole("button", { name: /^Messages default to / })
        .getAttribute("aria-label"),
      "the route's control does not name the route the closed issue holds"
    ).toBe(`Messages default to ${saved}`);
  } finally {
    unmount();
    restore();
  }
});

test("leaving the parent's or the route's editor gives the focus back to its row's control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();
  const control = (row: DetailsRow) => firstUsableIn(rowAt(row)) ?? null;

  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.set_parent }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
    await user.paste("CORE-9");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(document.activeElement, "Save parent by Enter left the focus on the page").toBe(
        control("parent")
      )
    );

    await within(rowAt("parent")).findByRole("link", { name: "CORE-9" });
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.edit_parent }));
    await user.click(within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(document.activeElement, "Cancel of the parent's editor left the focus on the page").toBe(
      control("parent")
    );
    expect(control("parent")).toHaveTextContent(CONTROL_LABELS.edit_parent);

    await user.click(screen.getByRole("button", { name: "Messages default to no route" }));
    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(document.activeElement, "Cancel of the route's editor left the focus on the page").toBe(
      control("route")
    );
  } finally {
    unmount();
    restore();
  }
});

test("on a closed issue, leaving the parent's or the route's editor hands the focus to Development's heading", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();
  const heading = () => screen.getByRole("button", { name: MARGIN_SECTION_NAMES.development });

  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.set_parent }));
    await screen.findByLabelText(PROPERTY_LABELS.parent);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      document.activeElement,
      "Cancel of the parent's editor on a closed issue did not give the focus to Development's heading"
    ).toBe(heading());

    drawIssue(getIssue, queryClient, issue);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await screen.findByLabelText(PROPERTY_LABELS.route);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      document.activeElement,
      "Cancel of the route's editor on a closed issue did not give the focus to Development's heading"
    ).toBe(heading());
  } finally {
    unmount();
    restore();
  }
});

test("the refused route's Retry hands its focus to the editor's box while it is open, and a close made elsewhere that takes it away leaves its focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const route = "role:legion-controller-core";
  const refuse = () =>
    patchIssue.mockImplementationOnce(() =>
      Promise.reject(new ApiError(400, { code: "ROUTE_INVALID", error: "invalid route" }))
    );
  const { queryClient, unmount } = renderDetails();
  const retryOfRoute = () =>
    within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.retry });
  const refused = () =>
    waitFor(() =>
      expect(within(rowAt("route")).queryByRole("alert")?.textContent).toBe("invalid route")
    );

  try {
    refuse();
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.paste(route);
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await refused();
    await user.click(
      within(rowAt("route")).getByRole("button", { name: `Messages default to ${route}` })
    );
    const box = await screen.findByLabelText(PROPERTY_LABELS.route);
    act(() => retryOfRoute().focus());
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(
        within(rowAt("route")).queryByRole("alert"),
        "the refusal is still said after the route landed"
      ).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "the route landed with its editor open, and the focus did not go to the editor's box"
    ).toBe(box);

    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    refuse();
    await user.click(screen.getByRole("button", { name: `Messages default to ${route}` }));
    await user.clear(await screen.findByLabelText(PROPERTY_LABELS.route));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await refused();
    act(() => retryOfRoute().focus());
    drawIssue(getIssue, queryClient, { ...closedIssue, route });
    expect(
      within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry }),
      "the refusal of a route on a closed issue offers a Retry that sends nothing"
    ).toBeNull();
    await settleFocus();
    expect(
      document.activeElement,
      "the Retry went as the issue closed elsewhere, and the focus left the page's body though the reader pressed nothing"
    ).toBe(document.body);
  } finally {
    unmount();
    restore();
  }
});

test("a close made elsewhere leaves the focus on the parent's link, which still takes a press", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, parent: "CORE-2" });
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    const link = await screen.findByRole("link", { name: "CORE-2" });
    act(() => link.focus());
    drawIssue(getIssue, queryClient, { ...closedIssue, parent: "CORE-2" });
    await waitFor(() =>
      expect(
        within(rowAt("parent")).queryByRole("button", { name: CONTROL_LABELS.edit_parent }),
        "the close left Edit parent issue on the page"
      ).toBeNull()
    );
    expect(document.activeElement, "the close moved the focus off the parent's link").toBe(link);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("a close made elsewhere leaves the focus on the blocked-by editor's Save while its save is out", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() => new Promise(() => undefined));
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-3");
    const save = screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by });
    await user.click(save);
    await waitFor(() =>
      expect(save, "Save takes a press while its save is out").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(document.activeElement, "the save moved the focus off Save").toBe(save);
    drawIssue(getIssue, queryClient, closedIssue);
    await waitFor(() =>
      expect(
        screen.getByRole("button", { name: "Messages default to no route" }),
        "the close left the route's control enabled"
      ).toBeDisabled()
    );
    expect(document.activeElement, "the close moved the focus off the busy Save").toBe(save);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("with no pin, Pinned reads None and sends no request", async () => {
  const { pinReads, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    expect(pins).toHaveTextContent(CONTROL_LABELS.none);
    expect(within(pins).queryAllByRole("link")).toHaveLength(0);
    await waitFor(() => expect(api.listProjects).toHaveBeenCalled());
    expect(
      pinReads.asks.mock.calls.filter(([, state]) => state === "all"),
      "Pinned read the issue's questions with no pin"
    ).toEqual([]);
    expect(
      pinReads.comments,
      "Pinned read the issue's comments with no pin"
    ).not.toHaveBeenCalled();
    expect(
      pinReads.messages,
      "Pinned read the issue's messages with no pin"
    ).not.toHaveBeenCalled();
  } finally {
    unmount();
    restore();
  }
});

test("Pinned says no None until the reader's state has answered, and None once it holds no pin", async () => {
  const { getMyState, restore } = stubIssueApi();
  const state = Promise.withResolvers<UserState>();
  getMyState.mockImplementation(() => state.promise);
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    await waitFor(() => expect(getMyState).toHaveBeenCalled());
    expect(pins, "Pinned says None before the reader's state has answered").not.toHaveTextContent(
      CONTROL_LABELS.none
    );
    await act(async () =>
      state.resolve({ "CORE-1": { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 } })
    );
    await waitFor(() =>
      expect(
        pins,
        "Pinned does not say None once the reader's state holds no pin"
      ).toHaveTextContent(CONTROL_LABELS.none)
    );
  } finally {
    unmount();
    restore();
  }
});

test("with a pin, a window focus past 30 s reads none of Pinned's questions, comments and messages again", async () => {
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(
    pinnedState(conversationItemId("comment", "4a7c2e19-8b3d-4f60-a1e5-6c9d0b2f3e47"))
  );
  const client = appClient();
  const { unmount } = renderDetails(undefined, undefined, client);

  try {
    const pinnedAsks = () => pinReads.asks.mock.calls.filter(([, state]) => state === "all");
    await waitFor(() => {
      expect(pinnedAsks()).toHaveLength(1);
      expect(pinReads.comments).toHaveBeenCalledTimes(1);
      expect(pinReads.messages).toHaveBeenCalledTimes(1);
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    expect(pinnedAsks(), "a window focus read Pinned's questions again").toHaveLength(1);
    expect(pinReads.comments, "a window focus read Pinned's comments again").toHaveBeenCalledTimes(
      1
    );
    expect(pinReads.messages, "a window focus read Pinned's messages again").toHaveBeenCalledTimes(
      1
    );
  } finally {
    unmount();
    restore();
    restoreWindowFocus();
  }
});

function pinnedState(...ids: string[]): UserState {
  return {
    "CORE-1": { dismissed: ids.map(pinnedItemMarker), last_read_seq: 0, pinned: false, seq: 0 },
  };
}

function commentOf(id: string, body: string, tree?: DisplayTree): CommentWithTrees {
  return {
    ...commentDeliveryFields(),
    anchor: null,
    ask_id: null,
    author: { id: "alice", kind: "user" },
    body,
    ...(tree === undefined ? {} : { body_tree: tree }),
    created_at: "2026-09-09T00:00:00Z",
    edited_at: null,
    id,
    issue_key: "CORE-1",
    reply_to: null,
    resolved: false,
    resolved_at: null,
    resolved_by: null,
    suggestion: null,
    turn: null,
  };
}

function messageOf(
  id: string,
  body: string,
  more: Partial<MessageWithTrees> = {}
): MessageWithTrees {
  return {
    author: { id: "alice", kind: "user" },
    body,
    broadcast_id: null,
    created_at: "2026-09-09T00:00:00Z",
    deliveries: [],
    ...messageCorrectionFields(),
    id,
    in_reply_to: null,
    issue_key: "CORE-1",
    reply_block: null,
    target: null,
    ...more,
  };
}

test("a pin whose words are not read yet is drawn by its kind's word, never its id", async () => {
  const id = "5b0f9e64-2c1d-4a7e-8f3b-91d2c6a4e870";
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(pinnedState(conversationItemId("comment", id)));
  const comments = Promise.withResolvers<CommentWithTrees[]>();
  pinReads.comments.mockImplementation(() => comments.promise);
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const link = await within(pins).findByRole("link");
    await waitFor(() => expect(pinReads.comments).toHaveBeenCalled());
    expect(
      link.textContent,
      "the pin is not drawn by its kind's word while its words are unread"
    ).toBe(NODE_TYPE_NAMES.comment);
    for (const part of id.split("-")) {
      expect(link.textContent, "the pin is drawn by its comment's id").not.toContain(part);
    }

    comments.resolve([commentOf(id, "Ship the fix tonight. Then watch the board.")]);
    await waitFor(() =>
      expect(
        within(pins).getByRole("link").textContent,
        "the pin is not drawn by its comment's first line once the comments are read"
      ).toBe("Ship the fix tonight.")
    );
  } finally {
    unmount();
    restore();
  }
});

test("a pinned handoff is drawn by its kind's word and opens the history", async () => {
  const { getMyState, restore } = stubIssueApi();
  getMyState.mockResolvedValue(
    pinnedState(conversationItemId("handoff", "8e2d4c1a-7b3f-4e9d-a6c5-0f1b2d3e4a5c"))
  );
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const link = await within(pins).findByRole("link");
    expect(link.textContent).toBe(NODE_TYPE_NAMES.handoff);
    expect(link, "the handoff's pin does not open the history").toHaveAttribute(
      "href",
      "/issues/CORE-1/activity"
    );
  } finally {
    unmount();
    restore();
  }
});

test("a pinned comment written in markdown is drawn by its words, without the marks", async () => {
  const id = "3c9a7e15-6d2b-4f80-b1e4-7a5c9d0e2f36";
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(pinnedState(conversationItemId("comment", id)));
  const reading: DisplayTree = {
    content: [
      {
        content: [
          { marks: [{ type: "strong" }], text: "Bold", type: "text" },
          { text: " words. Then more.", type: "text" },
        ],
        type: "paragraph",
      },
    ],
    type: "doc",
  };
  pinReads.comments.mockResolvedValue([commentOf(id, "**Bold** words. Then more.", reading)]);
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    await waitFor(() =>
      expect(
        within(pins).getByRole("link").textContent,
        "the pin is not drawn by its comment's words"
      ).toBe("Bold words.")
    );
    expect(within(pins).getByRole("link").textContent).not.toContain("*");
  } finally {
    unmount();
    restore();
  }
});

test("a pin's line reads an issue reference as its key alone", async () => {
  await warmMarkdownRenderer();
  const id = "7a1c3e5f-9b2d-4e6a-8c0f-1d3b5a7c9e20";
  const address = buildDispatchReference({ key: "CORE-2", kind: "issue" });
  const body = `Wait on ${address} first. Then ship.`;
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(pinnedState(conversationItemId("comment", id)));
  pinReads.comments.mockResolvedValue([commentOf(id, body, displayTree(body))]);
  const published = publishedNames(new Map([[address, "Ship the release"]]));
  const { unmount } = renderDetails(() => <Publisher published={published} />);

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    await waitFor(() =>
      expect(
        within(pins).getByRole("link").textContent,
        "the pin does not read its issue reference as its key alone"
      ).toBe("Wait on CORE-2 first.")
    );
    expect(within(pins).getByRole("link").textContent).not.toContain("dispatch://");
  } finally {
    unmount();
    restore();
  }
});

const PIN_EDITED_AT = "2026-09-09T01:00:00Z";
const PIN_DELETED_AT = "2026-09-09T02:00:00Z";

const UNNAMED_SESSION: Actor = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" };

function pinRow(id: string): HTMLElement {
  const row = document.querySelector(`[data-pin="${id}"]`);
  if (!(row instanceof HTMLElement)) throw new Error(`Pinned draws no row for ${id}`);
  return row;
}

function pinLink(id: string): HTMLElement {
  return within(pinRow(id)).getByRole("link");
}

test("a pinned comment and a pinned message their authors edited say edited after their lines", async () => {
  const comment = "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d";
  const message = "7b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e";
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(
    pinnedState(conversationItemId("comment", comment), conversationItemId("message", message))
  );
  pinReads.comments.mockResolvedValue([
    {
      ...commentOf(comment, "Ship the fix tonight. Then watch the board."),
      edited_at: PIN_EDITED_AT,
    },
  ]);
  pinReads.messages.mockResolvedValue([
    {
      message: messageOf(message, "Hold the deploy. Until Friday.", { edited_at: PIN_EDITED_AT }),
      replies: [],
    },
  ]);
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const mark = ` · ${CONTROL_LABELS.post_edited}`;
    for (const [kind, id, line] of [
      ["comment", comment, "Ship the fix tonight."],
      ["message", message, "Hold the deploy."],
    ] as const) {
      const pin = conversationItemId(kind, id);
      await waitFor(() =>
        expect(
          pinLink(pin).textContent,
          `the pinned ${kind} its author edited is not drawn by its line, then the edited mark`
        ).toBe(`${line}${mark}`)
      );
      expect(
        pinLink(pin).querySelector("[data-page-chrome]")?.textContent,
        `the pinned ${kind}'s edited mark is not the page's own word`
      ).toBe(mark);
    }
  } finally {
    unmount();
    restore();
  }
});

test("a pinned comment and a pinned message their authors deleted are drawn as the deleted line", async () => {
  const comment = "8c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f";
  const message = "9d4e5f6a-7b8c-4d9e-bf0a-2b3c4d5e6f7a";
  const deletion = { deleted_at: PIN_DELETED_AT, deleted_by: UNNAMED_SESSION };
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(
    pinnedState(conversationItemId("comment", comment), conversationItemId("message", message))
  );
  pinReads.comments.mockResolvedValue([
    { ...commentOf(comment, "Ship the fix tonight."), ...deletion },
  ]);
  pinReads.messages.mockResolvedValue([
    { message: messageOf(message, "Hold the deploy.", deletion), replies: [] },
  ]);
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const opening = `${CONTROL_LABELS.post_deleted_by} ${CONTROL_LABELS.unnamed_author} · `;
    for (const [kind, id, words] of [
      ["comment", comment, "Ship the fix tonight."],
      ["message", message, "Hold the deploy."],
    ] as const) {
      const pin = conversationItemId(kind, id);
      await waitFor(() =>
        expect(
          pinLink(pin).querySelector("[data-post-deleted]")?.textContent?.slice(0, opening.length),
          `the pinned ${kind} its author deleted is not drawn as the deleted line, its actor named as the page names an author`
        ).toBe(opening)
      );
      const link = pinLink(pin);
      expect(
        link.textContent,
        `the pinned ${kind} its author deleted draws its words`
      ).not.toContain(words);
      expect(
        link.textContent,
        `the pinned ${kind}'s deleted line names its actor by its id`
      ).not.toContain(UNNAMED_SESSION.id.slice(0, 8));
      expect(link, `the pinned ${kind} its author deleted is no link to it`).toHaveAttribute(
        "href",
        buildIssuePath({ id, key: "CORE-1", kind })
      );
    }
  } finally {
    unmount();
    restore();
  }
});

function commentCreated(
  id: number,
  body: string,
  editedAt: string | null
): Extract<DispatchEvent, { type: "comment.created" }> {
  const alice = { id: "alice", kind: "user" } as const;
  return {
    actor: alice,
    created_at: "2026-09-09T00:00:00Z",
    id,
    issue_key: "CORE-1",
    notify: false,
    payload: {
      anchor: null,
      answers: null,
      artifact_id: null,
      artifact_name: "",
      ask_id: null,
      author: alice,
      body,
      created_at: "2026-09-09T00:00:00Z",
      deleted_at: null,
      deleted_by: null,
      deliveries: [],
      edited_at: editedAt,
      id: `comment-${id}`,
      issue_key: "CORE-1",
      mentions: [],
      reply_block: null,
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
      turn: null,
    },
    seq: id,
    type: "comment.created",
  };
}

test("a pinned history line of an edited post's event says edited after the line", async () => {
  const edited = commentCreated(21, "Hold the deploy.", PIN_EDITED_AT);
  const standing = commentCreated(22, "Ship on Friday.", null);
  const { getMyState, restore } = stubIssueApi();
  getMyState.mockResolvedValue(pinnedState(eventItemId(edited), eventItemId(standing)));
  const client = detailsQueryClient();
  client.setQueryData<InfiniteData<DispatchEvent[]>>(["events", "CORE-1", "history"], {
    pageParams: [null],
    pages: [[]],
  });
  const readByIds = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.ids === undefined ? [] : [edited, standing]
  );
  const { unmount } = renderDetails(undefined, undefined, client);

  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const mark = ` · ${CONTROL_LABELS.post_edited}`;
    await waitFor(() =>
      expect(
        pinRow(eventItemId(edited)).textContent,
        "the pinned line of an edited post's event does not say edited after the line"
      ).toContain(`Hold the deploy.${mark}`)
    );
    expect(
      [...pinRow(eventItemId(edited)).querySelectorAll("[data-page-chrome]")].map(
        (chrome) => chrome.textContent
      ),
      "the pinned line's edited mark is not the page's own word"
    ).toContain(mark);
    const line = pinRow(eventItemId(standing)).textContent;
    expect(line).toContain("Ship on Friday.");
    expect(line, "the pinned line of a post nobody edited says edited").not.toContain(mark);
    expect(
      readByIds,
      "Pinned did not read its two pinned events by their ids"
    ).toHaveBeenCalledWith("CORE-1", { ids: "21,22" });
  } finally {
    unmount();
    readByIds.mockRestore();
    restore();
  }
});

test("Unpin gives the focus to the next pin, else the one before, else the Pinned heading", async () => {
  const user = userEvent.setup();
  const { getMyState, pinReads, restore } = stubIssueApi();
  const [first, second, third] = [
    "1d4f0a6e-3b2c-4e8d-9a7f-5c6b1e2d3f40",
    "2e5a1b7f-4c3d-4f9e-8b6a-6d7c2f3e4a51",
    "3f6b2c8a-5d4e-4a0f-9c7b-7e8d3a4f5b62",
  ] as const;
  getMyState.mockResolvedValue({
    "CORE-1": {
      dismissed: [first, second, third].map((id) =>
        pinnedItemMarker(conversationItemId("comment", id))
      ),
      last_read_seq: 0,
      pinned: false,
      seq: 0,
    },
  });
  pinReads.comments.mockResolvedValue([
    commentOf(first, "First pin."),
    commentOf(second, "Second pin."),
    commentOf(third, "Third pin."),
  ]);
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(new Promise(() => undefined));
  const { unmount } = renderDetails();
  const unpin = async (id: string) => {
    const row = document.querySelector(`[data-pin="${conversationItemId("comment", id)}"]`);
    if (!(row instanceof HTMLElement)) throw new Error(`Pinned draws no row for ${id}`);
    act(() => within(row).getByRole("button", { name: CONTROL_LABELS.unpin }).focus());
    await user.keyboard("{Enter}");
  };

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    await within(pins).findByRole("link", { name: "Third pin." });

    await unpin(second);
    await waitFor(() => expect(within(pins).getAllByRole("link")).toHaveLength(2));
    expect(document.activeElement, "Unpin did not give the focus to the next pin").toBe(
      within(pins).getByRole("link", { name: "Third pin." })
    );

    await unpin(third);
    await waitFor(() => expect(within(pins).getAllByRole("link")).toHaveLength(1));
    expect(
      document.activeElement,
      "Unpin of the last pin did not give the focus to the one before it"
    ).toBe(within(pins).getByRole("link", { name: "First pin." }));

    await unpin(first);
    await waitFor(() => expect(pins).toHaveTextContent(CONTROL_LABELS.none));
    expect(
      document.activeElement,
      "Unpin of the only pin did not give the focus to the Pinned heading"
    ).toBe(within(pins).getByRole("heading", { name: CONTROL_LABELS.pinned }));
  } finally {
    unmount();
    putIssueState.mockRestore();
    restore();
  }
});

test("Unpin of the last pin drawn gives the focus to the pin drawn in its place", async () => {
  const user = userEvent.setup();
  const { getMyState, pinReads, restore } = stubIssueApi();
  const ids = numbered("6d9f3a4b-8c5e-4fa0-9b2c-3d4e5f6a7b", PAGE_SIZE + 5);
  const words = (index: number) => `Pin ${String(index + 1).padStart(2, "0")}.`;
  getMyState.mockResolvedValue(pinnedState(...ids.map((id) => conversationItemId("comment", id))));
  pinReads.comments.mockResolvedValue(ids.map((id, index) => commentOf(id, words(index))));
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(new Promise(() => undefined));
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    await within(pins).findByRole("link", { name: words(PAGE_SIZE - 1) });
    const rows = () => within(pins).getAllByRole("listitem");
    expect(rows(), "Pinned does not draw its first 20 pins").toHaveLength(PAGE_SIZE);
    const last = rows()[PAGE_SIZE - 1];
    if (last === undefined) throw new Error("Pinned draws no 20th pin");
    act(() => within(last).getByRole("button", { name: CONTROL_LABELS.unpin }).focus());
    await user.keyboard("{Enter}");

    await waitFor(() => expect(last.isConnected, "the 20th pin's row stayed").toBe(false));
    expect(rows(), "Pinned does not draw 20 pins after the Unpin").toHaveLength(PAGE_SIZE);
    const inItsPlace = within(pins).getByRole("link", { name: words(PAGE_SIZE) });
    expect(rows()[PAGE_SIZE - 1]?.contains(inItsPlace), "the 21st pin is not drawn 20th").toBe(
      true
    );
    expect(
      document.activeElement,
      `Unpin of the last pin drawn did not give the focus to the pin drawn in its place (focus: ${document.activeElement?.textContent})`
    ).toBe(inItsPlace);
  } finally {
    unmount();
    putIssueState.mockRestore();
    restore();
  }
});

const FIRST_PIN = "4b7d1e2f-6a3c-4d8e-9f0a-1b2c3d4e5f60";
const SECOND_PIN = "5c8e2f3a-7b4d-4e9f-8a1b-2c3d4e5f6a71";
const PIN_WORDS: Readonly<Record<string, string>> = {
  [FIRST_PIN]: "First pin.",
  [SECOND_PIN]: "Second pin.",
};

const SESSION_ROUTE = "session:7d9f3a4b-8c5e-4fa0-9b2c-3d4e5f6a7b82";
const ROLE_ROUTE = "role:legion-controller-core";

interface Held {
  readonly issue?: IssueDetails;
  readonly pins?: readonly string[];
  readonly waiting?: readonly string[];
}

interface TakenAway {
  readonly after: Held;
  readonly before: Held;
  readonly focused: (user: UserEvent) => Promise<HTMLElement>;
}

async function drawnRow(name: string): Promise<HTMLElement> {
  await screen.findByText(name, { exact: true, selector: "[data-page-chrome]" });
  return detailsRow(name);
}

function detailsPanel(): HTMLElement {
  const panel = screen
    .getByRole("button", { name: MARGIN_SECTION_NAMES.development })
    .closest("section")?.parentElement;
  if (!(panel instanceof HTMLElement)) throw new Error("Details draws no panel");
  return panel;
}

async function firstPinLink(): Promise<HTMLElement> {
  const section = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
  return within(section).findByRole("link", { name: PIN_WORDS[FIRST_PIN] });
}

function drawnAdd(): Promise<HTMLElement> {
  return waitFor(() => {
    const control = addMenuControl();
    if (!(control instanceof HTMLElement)) throw new Error("Add is not drawn");
    return control;
  });
}

async function openAddMenu(user: UserEvent): Promise<HTMLElement> {
  await user.click(await drawnAdd());
  return screen.findByRole("menu", { name: CONTROL_LABELS.add });
}

function addEntry(property: string): HTMLElement {
  return within(screen.getByRole("menu", { name: CONTROL_LABELS.add })).getByRole("menuitem", {
    name: property,
  });
}

function routeControl(): HTMLElement {
  return within(rowAt("route")).getByRole("button", { name: /^Messages default to / });
}

const advancingOne: IssueDetails = { ...issue, advances: [{ id: "PRI-7", inherited: false }] };

const TAKEN_AWAY: readonly (readonly [string, TakenAway])[] = [
  [
    "Pinned's link, its pin unpinned in another session",
    {
      after: { pins: [SECOND_PIN] },
      before: { pins: [FIRST_PIN, SECOND_PIN] },
      focused: firstPinLink,
    },
  ],
  [
    "Pinned's Unpin, its pin unpinned in another session",
    {
      after: { pins: [SECOND_PIN] },
      before: { pins: [FIRST_PIN, SECOND_PIN] },
      focused: async () => {
        await firstPinLink();
        const row = document.querySelector(
          `[data-pin="${conversationItemId("comment", FIRST_PIN)}"]`
        );
        if (!(row instanceof HTMLElement)) throw new Error("Pinned draws no row for the first pin");
        return within(row).getByRole("button", { name: CONTROL_LABELS.unpin });
      },
    },
  ],
  [
    "Pinned's last link, its pin unpinned in another session",
    {
      after: { pins: [] },
      before: { pins: [FIRST_PIN] },
      focused: firstPinLink,
    },
  ],
  [
    "Blocks' None, another issue starting to wait on this one",
    {
      after: { waiting: ["CORE-5"] },
      before: { waiting: [] },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByText(CONTROL_LABELS.none),
    },
  ],
  [
    "a waiting issue's link in Blocks, that issue no longer waiting",
    {
      after: { waiting: ["CORE-6"] },
      before: { waiting: ["CORE-5", "CORE-6"] },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByRole("link", { name: "CORE-5" }),
    },
  ],
  [
    "Blocks' Show more, the issues that wait falling to 20",
    {
      after: { waiting: keysFrom2(PAGE_SIZE) },
      before: { waiting: keysFrom2(PAGE_SIZE + 1) },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByRole("button", { name: SHOW_MORE }),
    },
  ],
  [
    "Blocked by's link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: ["CORE-3"] } },
      before: { issue: { ...issue, blocked_by: ["CORE-2", "CORE-3"] } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocked_by)).findByRole("link", { name: "CORE-2" }),
    },
  ],
  [
    "Blocked by's last link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: [] } },
      before: { issue: { ...issue, blocked_by: ["CORE-2"] } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocked_by)).findByRole("link", { name: "CORE-2" }),
    },
  ],
  [
    "Referenced by's control, the last reference taken away",
    {
      after: { issue: { ...issue, referenced_by_count: 0 } },
      before: { issue: { ...issue, referenced_by_count: 3 } },
      focused: () => screen.findByRole("button", { name: referencedByControlName(undefined) }),
    },
  ],
  [
    "the parent's link, the parent cleared in another session",
    {
      after: { issue: { ...issue, parent: null } },
      before: { issue: { ...issue, parent: "CORE-2" } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.parent)).findByRole("link", { name: "CORE-2" }),
    },
  ],
  [
    "the route's control, the route moved into an agent's name in another session",
    {
      after: { issue: { ...issue, route: SESSION_ROUTE } },
      before: { issue: { ...issue, route: null } },
      focused: () => screen.findByRole("button", { name: "Messages default to no route" }),
    },
  ],
  [
    "the route's control, the route moved out of an agent's name in another session",
    {
      after: { issue: { ...issue, route: ROLE_ROUTE } },
      before: { issue: { ...issue, route: SESSION_ROUTE } },
      focused: async () => {
        await drawnRow(PROPERTY_LABELS.route);
        return routeControl();
      },
    },
  ],
  [
    "the agent's live link in the route's row, the route moved to a role in another session",
    {
      after: { issue: { ...issue, route: ROLE_ROUTE } },
      before: { issue: { ...issue, route: SESSION_ROUTE } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.route)).findByRole("link", {
          name: /^Open live conversation with /,
        }),
    },
  ],
  [
    "the claim row's None, a claim made in another session",
    {
      after: { issue: { ...issue, claim: sessionClaim } },
      before: {},
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.claim)).findByText(CONTROL_LABELS.none),
    },
  ],
  [
    "the claim's holder, the claim forced from the agent by a person",
    {
      after: {
        issue: {
          ...issue,
          claim: { actor: { id: "alice", kind: "user" }, at: "2026-09-24T08:00:00Z" },
        },
      },
      before: { issue: { ...issue, claim: sessionClaim } },
      focused: async () => {
        const [holder] = await within(await drawnRow(PROPERTY_LABELS.claim)).findAllByRole("link");
        if (holder === undefined) throw new Error("the claim's row draws no link to its holder");
        return holder;
      },
    },
  ],
  [
    "Release, the claim released in another session",
    {
      after: { issue: { ...issue, claim: null } },
      before: { issue: { ...issue, claim: sessionClaim } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.claim)).findByRole("button", {
          name: "Release the claim on CORE-1",
        }),
    },
  ],
  [
    "the failed release's Retry, the claim taken again in another session",
    {
      after: {
        issue: {
          ...issue,
          claim: reviewerClaim,
        },
      },
      before: { issue: { ...issue, claim: sessionClaim } },
      focused: async (user) => {
        const release = spyOn(api, "releaseIssueClaim").mockRejectedValueOnce(
          new Error("network error")
        );
        try {
          const row = await drawnRow(PROPERTY_LABELS.claim);
          await user.click(
            await within(row).findByRole("button", { name: "Release the claim on CORE-1" })
          );
          return await within(row).findByRole("button", { name: CONTROL_LABELS.retry });
        } finally {
          release.mockRestore();
        }
      },
    },
  ],
  [
    "a file's link, that file taken away",
    {
      after: { issue: withNotes(1) },
      before: { issue: withNotes(2) },
      focused: async () =>
        within(await screen.findByTestId("issue-files")).findByRole("link", {
          name: /^notes-02\.md/,
        }),
    },
  ],
  [
    "Files' Show more, the files falling to 20",
    {
      after: { issue: withNotes(PAGE_SIZE - 1) },
      before: { issue: withNotes(PAGE_SIZE) },
      focused: async () => {
        await screen.findByTestId("issue-files");
        return within(filesRow()).getByRole("button", { name: SHOW_MORE });
      },
    },
  ],
  [
    "a priority's link in Advances, that priority taken away in another session",
    {
      after: { issue: { ...issue, advances: [{ id: "PRI-8", inherited: false }] } },
      before: {
        issue: {
          ...issue,
          advances: [
            { id: "PRI-7", inherited: false },
            { id: "PRI-8", inherited: false },
          ],
        },
      },
      focused: async () =>
        within(await screen.findByTestId("issue-advances")).findByRole("link", { name: "PRI-7" }),
    },
  ],
  [
    "the add control beside Add, the first priority added in another session",
    {
      after: { issue: advancingOne },
      before: {},
      focused: () => screen.findByRole("button", { name: addPriorityControlName("CORE-1") }),
    },
  ],
  [
    "the Advances row's picker trigger, the last priority taken away in another session",
    {
      after: { issue },
      before: { issue: advancingOne },
      focused: async () =>
        within(await screen.findByTestId("issue-advances")).findByRole("button", {
          name: priorityTriggerName("CORE-1", false),
        }),
    },
  ],
  [
    "Add's menu entry, its property set in another session",
    {
      after: { issue: { ...issue, parent: "CORE-2" } },
      before: {},
      focused: async (user) => {
        await openAddMenu(user);
        return addEntry(PROPERTY_LABELS.parent);
      },
    },
  ],
  [
    "Add's bottom menu entry, its property set in another session while Add stays",
    {
      after: { issue: advancingOne },
      before: {},
      focused: async (user) => {
        await openAddMenu(user);
        return addEntry(PROPERTY_LABELS.advances);
      },
    },
  ],
  [
    "Add's menu entry, with Add itself, its only property set in another session",
    {
      after: { issue: { ...orphan, parent: "CORE-2" } },
      before: { issue: orphan },
      focused: async (user) => {
        await openAddMenu(user);
        return addEntry(PROPERTY_LABELS.parent);
      },
    },
  ],
  [
    "the repository's None, the repository set in another session",
    {
      after: { issue: { ...issue, repo: "acme/web", resolved_repo: "acme/web" } },
      before: {},
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.repository)).findByRole("button", {
          name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
        }),
    },
  ],
  [
    "the repository's text, the repository cleared in another session",
    {
      after: { issue },
      before: { issue: { ...issue, repo: "acme/web", resolved_repo: "acme/web" } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.repository)).findByRole("button", {
          name: repoTextControlName("CORE-1", {
            resolvedRepo: "acme/web",
            words: CONTROL_NAME_WORDS,
          }),
        }),
    },
  ],
  [
    "Add's menu entry, the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: async (user) => {
        await openAddMenu(user);
        return addEntry(PROPERTY_LABELS.parent);
      },
    },
  ],
  [
    "Add, the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: drawnAdd,
    },
  ],
  [
    "Set parent issue, the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () => screen.findByRole("button", { name: CONTROL_LABELS.set_parent }),
    },
  ],
  [
    "Blocked by's control, the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () => screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) }),
    },
  ],
  [
    "the route's control, disabled by the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () => screen.findByRole("button", { name: "Messages default to no route" }),
    },
  ],
  [
    "the labels' control, disabled by the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () =>
        screen.findByRole("button", {
          name: labelsControlName("CORE-1", {
            labels: [],
            saving: false,
            words: CONTROL_NAME_WORDS,
          }),
        }),
    },
  ],
  [
    "the add control beside Add, disabled by the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () => screen.findByRole("button", { name: addPriorityControlName("CORE-1") }),
    },
  ],
];

test.each(TAKEN_AWAY)(
  "%s: the focus stays on the page's body, and no element of Details takes it",
  async (_name, { after, before, focused }) => {
    const user = userEvent.setup();
    const { getIssue, getMyState, pinReads, restore } = stubIssueApi();
    const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
    const getReferences = spyOn(api, "getReferences");
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
    pinReads.comments.mockResolvedValue(
      Object.entries(PIN_WORDS).map(([id, words]) => commentOf(id, words))
    );
    const hold = (held: Held, queryClient?: QueryClient) => {
      const details = held.issue ?? issue;
      const state = pinnedState(
        ...(held.pins ?? []).map((id) => conversationItemId("comment", id))
      );
      const blocking: GraphReferences = {
        edges: (held.waiting ?? []).map((key) => waitingEdge(key, `Waits for ${key}`)),
        node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
      };
      getIssue.mockResolvedValue(details);
      getMyState.mockResolvedValue(state);
      getReferences.mockResolvedValue(blocking);
      if (queryClient === undefined) return;
      act(() => {
        queryClient.setQueryData(issueQuery("CORE-1").queryKey, details);
        queryClient.setQueryData(userStateQuery().queryKey, state);
        queryClient.setQueryData(["references", "to", reference, "blocked_by"], blocking);
      });
    };
    hold(before);
    const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
    const stopBlurring = emulateChromiumFocusFixup();

    try {
      const lost = await focused(user);
      act(() => lost.focus());
      expect(document.activeElement, "the case's element did not take the focus").toBe(lost);

      hold({ ...before, ...after }, queryClient);
      await waitFor(() =>
        expect(
          lost.isConnected && !lost.matches(":disabled"),
          "the change left the focused element on the page, taking a press"
        ).toBe(false)
      );
      expect(
        document.activeElement,
        "the element went, and the focus is not on the page's body"
      ).toBe(document.body);
      await settleFocus();
      expect(
        document.activeElement,
        "the focus left the page's body after the element went, though the reader pressed nothing"
      ).toBe(document.body);
      expect(
        detailsPanel().contains(document.activeElement),
        "an element of Details took the focus"
      ).toBe(false);
    } finally {
      stopBlurring();
      unmount();
      priorities.mockRestore();
      getReferences.mockRestore();
      restore();
    }
  }
);

test("a stale approval moves no approval control", async () => {
  const { getIssue, pinReads, restore } = stubIssueApi();
  const approval = {
    at: "2026-09-10T00:00:00Z",
    by: { id: "alice", kind: "user" as const },
    carries_version: null,
    latest_version: 3,
    state: "stale",
    version: 2,
  };
  const stale: IssueDetails = {
    ...issue,
    approval_gate: [
      { approval: null, artifact_id: null, step: "criteria" },
      { approval, artifact_id: specArtifact.id, step: "spec" },
    ],
    artifacts: [{ ...specArtifact, approval }],
  };
  getIssue.mockResolvedValue(stale);
  const { queryClient, unmount } = renderDetails();
  const actions = () =>
    within(screen.getByTestId("issue-details-approval-steps")).queryAllByRole("button", {
      name: /^(Approve|Request changes)\b/,
    });

  try {
    await waitFor(() => expect(pinReads.asks).toHaveBeenCalledWith("CORE-1", "open"));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    const steps = await screen.findByTestId("issue-details-approval-steps");
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(within(steps).getByText("Not requested")).not.toBeNull();
    expect(api.listProjects).toHaveBeenCalledTimes(1);
    expect(actions().length, "the stale approval moved Details' approval controls").toBeGreaterThan(
      0
    );

    pinReads.asks.mockImplementation(async (_key, state) =>
      state === "open"
        ? [
            {
              anchor: null,
              answer: null,
              artifact_id: specArtifact.id,
              asked_of: null,
              asked_of_at: null,
              asked_of_by: null,
              author: { id: "session-1", kind: "session" },
              block_id: null,
              created_at: "2026-09-11T00:00:00Z",
              edited_at: null,
              id: "ask-approval",
              issue_key: "CORE-1",
              kind: "approval",
              last_reply: null,
              multiple: false,
              options: [],
              question: "Approve the spec?",
              state: "open",
              urgency: "med",
              waiting_on: "human",
              waiting_on_person: "alice",
            },
          ]
        : []
    );
    await act(async () => {
      await queryClient.invalidateQueries({ queryKey: ["asks", "CORE-1", "open"] });
    });
    await waitFor(() =>
      expect(actions(), "a request waiting on the reader left Details' approval controls").toEqual(
        []
      )
    );
  } finally {
    unmount();
    restore();
  }
});
