import { expect, jest, type Mock, spyOn, test } from "bun:test";
import {
  type Actor,
  type ArchitectureSource,
  type CommentWithTrees,
  type DispatchEvent,
  type DisplayTree,
  type Issue,
  type IssueDetails,
  MAX_ISSUE_ADVANCES,
  MAX_ISSUE_BLOCKERS,
  type MessageWithTrees,
  type ReferenceTargets,
  type UserState,
} from "@legion/contracts";
import {
  type InfiniteData,
  QueryClient,
  QueryClientProvider,
  useQuery,
} from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useRef, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { emulateChromiumFocusFixup } from "../../../__tests__/chromium-focus-fixup";
import { commentDeliveryFields, movedMessage } from "../../../__tests__/comment-fixture";
import { displayTree } from "../../../__tests__/display-trees";
import { realClock, tick } from "../../../__tests__/fake-clock";
import { nextFrame } from "../../../__tests__/frames";
import { framesByHand } from "../../../__tests__/held-frames";
import { pressAsInputMethod } from "../../../__tests__/input-method-keys";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { lateEndings } from "../../../__tests__/late-endings";
import { messageCorrectionFields } from "../../../__tests__/message-fixture";
import { prioritiesAnswer } from "../../../__tests__/priorities-answer";
import { answerIssuePatches } from "../../../__tests__/send-answers";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api, NetworkError } from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, referenceTargetsQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import { isLiveQuery, refreshQueries } from "../../../api/query-refresh";
import { KeymapProvider } from "../../../components/KeymapProvider";
import { appKeymap, useKeymapScope } from "../../../hooks/keymap";
import { userPreferenceStorageKey } from "../../../hooks/userPreference";
import { pageFailedText } from "../../../theme/classes";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { dueDateControlName, dueDateTextControlName } from "../../issue/DueDateControl";
import { COMPONENT_CHIP, componentsControlName } from "../../issue/IssueComponentsLine";
import { labelsControlName } from "../../issue/IssueLabels";
import { conversationItemId, eventItemId, pinnedItemMarker, stateForIssue } from "../../issue/pins";
import { repoControlName, repoTextControlName } from "../../issue/RepoControl";
import { useDetailsFocusKeeper } from "../../margin/details-focus-keeper";
import { type DocumentBridge, MarginProvider, useMargin } from "../../margin/margin-context";
import { issue as marginIssue, specArtifact } from "../../margin/margin-fixture";
import {
  addPriorityControlName,
  priorityTriggerName,
  savingPriorityTriggerName,
} from "../../priorities/IssuePriorityLine";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../../refs/page-routes";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { buildDispatchReference } from "../../refs/routes";
import { stoppedWriteNote } from "../../writes/keyed-write";
import {
  DetailsDrawerPane,
  DetailsDrawerShell,
  detailsDrawerClient,
} from "../details-drawer-fixture";
import { blockedByControlName } from "../details-names";
import { emptyDetailsReads } from "../details-reads-fixture";
import {
  DETAILS_OPENER_ATTRIBUTE,
  DETAILS_ROW_ATTRIBUTE,
  type DetailsRow,
  useOpenDetailsAt,
} from "../details-rows";
import { Opener } from "../details-rows-fixture";
import type { IssueField } from "../IssueFieldForms";
import {
  narrowIssue,
  patchAnswer,
  reviewerClaim,
  sessionClaim,
  settleFocus,
} from "../issue-fixtures";
import {
  DETAILS_ATTRIBUTE,
  FilledMarginSlot,
  type MarginDrawer,
  type MarginDrawerCause,
  MarginSlotProvider,
  useMarginDrawer,
  useMarginSlotFill,
} from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { HELP_LINES, PROPERTY_GROUP_NAMES, type PropertyGroupName } from "../page-structure";
import {
  ANSWER_LINES,
  BLOCKED_BY_REFUSALS,
  CONTROL_LABELS,
  DUE_DATE_REFUSALS,
  FILE_WORDS,
  NODE_TYPE_NAMES,
  STATE_LINES,
} from "../page-words";
import { Publisher, publishedNames } from "../projection-fixture";
import { PROPERTY_LABELS } from "../property-labels";
import { FollowingReaderActsProvider } from "../reader-acts";
import { architecture, offPageColours } from "../shared-controls-fixture";
import { PAGE_SIZE, SHOW_MORE, showMoreName } from "../show-more-fixture";
import { DetailsSlot } from "../slots/details";
import { AppProviders, renderAtBrowserEntry } from "../slots/stage-fixtures";
import { firstUsableIn } from "../usable-control";
import { blockedByRefusal } from "../useIssueBlockedBy";
import { IssueWritesProvider, useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { appClient, focusPastStaleness, restoreWindowFocus } from "../window-focus-fixture";
import { IssuePropertyGroups } from "./IssuePropertyGroups";
import { PROPERTY_GROUPS } from "./property-folds";
import { RELATION_TITLES_WAIT_MS } from "./relation-titles";
import { PARENT_ERROR_ID } from "./WhereItSitsGroup";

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

function readFailure(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "read failed" });
}

function refusedBeforeItsKey(): ApiError {
  return new ApiError(
    403,
    { code: "FORBIDDEN", error: "this credential may not write issues" },
    undefined,
    undefined,
    true
  );
}

function issueLinkName(key: string): RegExp {
  return new RegExp(`^${key}(?: |$)`, "u");
}

function keysFrom2(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `CORE-${index + 2}`);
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
  return new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
}

function renderDetails(
  beside?: (issue: IssueDetails) => ReactNode,
  drawer?: MarginDrawer,
  queryClient = detailsQueryClient(),
  Panel: (props: { issue: IssueDetails; state: UserState | undefined }) => ReactNode = Details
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
                        <Panel issue={details} state={state} />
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
  const legion = legionIssueQuery("CORE-1").queryKey;
  if (queryClient.getQueryData(legion) === undefined) {
    queryClient.setQueryData(legion, { ...configuredFalse, issue: "CORE-1", project: "CORE" });
  }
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
    <IssuePropertyGroups
      documentArtifact={primarySpec(issue)}
      drawerBox={null}
      editingField={editingField}
      isClosed={issue.closed_at !== null}
      issue={issue}
      onEditingField={setEditingField}
      state={state}
      writes={writes}
    />
  );
}

function KeptDetails({ issue, state }: { issue: IssueDetails; state: UserState | undefined }) {
  const box = useRef<HTMLElement>(null);
  useDetailsFocusKeeper(box, true);
  return (
    <aside ref={box} {...{ [DETAILS_ATTRIBUTE]: "" }}>
      <Details issue={issue} state={state} />
    </aside>
  );
}

const TITLES_NOT_LOADED = "Could not load the titles of these issues.";
const TITLES_NOT_REFRESHED =
  "Could not refresh the titles of these issues. Showing what was last loaded.";
const TITLES_RETRY = "Retry loading the titles of these issues";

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
  const row = document.querySelector(`[data-details-property="${CSS.escape(name)}"]`);
  if (!(row instanceof HTMLElement)) throw new Error(`Details draws no ${name} row`);
  return row;
}

const FOLDS = userPreferenceStorageKey("alice", "issue.property-groups");

function groupFold(group: PropertyGroupName): HTMLElement {
  return screen.getByRole("button", { name: PROPERTY_GROUP_NAMES[group] });
}

function rowAt(row: DetailsRow): HTMLElement {
  const found = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`Details draws no ${row} row`);
  return found;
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

test.each(lateEndings)(
  "a blocked-by save %s says it may have been saved, and Save sends it anew",
  async (_ending, { end, stopped }) => {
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
      await end(queryClient, patchIssue);
      const stoppedLine = screen.getByRole("alert");
      expect(stoppedLine.textContent).toBe(
        stoppedWriteNote("what CORE-1 waits on", "saved", {
          anew: "Saving again sends what the box holds now as a new write.",
          stopped,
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
      expect(patchIssue).toHaveBeenLastCalledWith(
        "CORE-1",
        { blocked_by: ["CORE-9"] },
        keyedAttempt
      );
      expect(
        patchIssue.mock.calls.at(-1)?.[2].key,
        "Save asked the stopped save again under its key"
      ).not.toBe(stoppedKey);
      await act(async () =>
        saved.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-9"], needs: ["CORE-9"] }))
      );
      await waitFor(() =>
        expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
      );
    } finally {
      realClock();
      unmount();
      restore();
    }
  }
);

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
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-2"], needs: ["CORE-2"] });
  const { unmount } = renderDetails();

  try {
    expect(await screen.findByRole("link", { name: issueLinkName("CORE-2") })).toBeInTheDocument();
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
    expect(await screen.findByRole("link", { name: issueLinkName("CORE-3") })).toBeInTheDocument();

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

    saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-9"], needs: ["CORE-9"] }));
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

test("closing Where it sits keeps the blocked-by editor and its typed list, and a refusal that lands after the close unfolds it to say the refusal", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const calls: DrawerCall[] = [];
  const { queryClient, unmount } = renderDetails(
    undefined,
    undefined,
    detailsQueryClient(),
    refusalPanel(calls)
  );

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

    const where = groupFold("where");
    await user.click(where);
    expect(
      screen.queryByRole("textbox", { name: "Issues CORE-1 waits on" }),
      "a closed Where it sits still shows the blocked-by editor"
    ).toBeNull();
    saving.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    await waitFor(() =>
      expect(
        groupFold("where"),
        "the refusal that landed while Where it sits was closed left it closed"
      ).toHaveAttribute("aria-expanded", "true")
    );
    expect(
      calls.filter(({ cause }) => cause === "refusal"),
      "the refusal opened a Details that was open already"
    ).toEqual([]);
    expect(
      screen.queryAllByLabelText("Issues CORE-1 waits on"),
      "closing Where it sits threw away the open blocked-by editor"
    ).toHaveLength(1);
    expect(
      screen.getByLabelText<HTMLInputElement>("Issues CORE-1 waits on").value,
      "closing Where it sits threw away the list typed into the editor"
    ).toBe("CORE-2 CORE-9");
    expect(
      screen.queryByRole("alert")?.textContent,
      "the refusal that landed while Where it sits was closed is drawn nowhere"
    ).toBe("There is no issue CORE-9.");
  } finally {
    unmount();
    restore();
    window.localStorage.removeItem(FOLDS);
  }
});

test("closing Code hides its rows alone and keeps the repository box's refused draft for its next open", async () => {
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

    const code = groupFold("code");
    await user.click(code);
    expect(code).toHaveAttribute("aria-expanded", "false");
    expect(box(), "a closed Code still shows the repository's box").toBeNull();
    expect(
      detailsRow(PROPERTY_LABELS.components),
      "a closed Code still shows its Components row"
    ).not.toBeVisible();
    expect(
      screen.getByRole("button", { name: blockedByControlName("CORE-1", 0) }),
      "closing Code hid the Blocked by row of Where it sits"
    ).toBeVisible();

    await user.click(code);
    expect(box(), "closing Code threw away the repository's box and its draft").not.toBeNull();
    expect(box(), "closing Code threw away the name typed into the box").toHaveValue("acme");
    expect(
      box(),
      "closing Code threw away the box's refusal of the name typed into it"
    ).toHaveAttribute("aria-invalid", "true");
  } finally {
    unmount();
    restore();
    window.localStorage.removeItem(FOLDS);
  }
});

const READ_GATES = [
  "while the drawer is shut",
  "while its group is folded",
  "before the first paint",
] as const;

type ReadGate = (typeof READ_GATES)[number];

function renderGated(group: PropertyGroupName, gate: ReadGate) {
  const frames = gate === "before the first paint" ? framesByHand() : undefined;
  if (gate === "while its group is folded") window.localStorage.setItem(FOLDS, group);
  const view = renderDetails(
    undefined,
    gate === "while the drawer is shut" ? SHUT_DRAWER : OPEN_DRAWER
  );
  return {
    lift: async (user: UserEvent) => {
      if (gate === "while the drawer is shut") view.redraw(OPEN_DRAWER);
      if (gate === "while its group is folded") await user.click(groupFold(group));
      if (frames !== undefined) await frames.run();
    },
    restore: () => {
      view.unmount();
      frames?.restore();
      window.localStorage.removeItem(FOLDS);
    },
  };
}

async function settleReads(): Promise<void> {
  await act(async () => {
    await new Promise((settled) => setTimeout(settled, 50));
  });
}

const RELATED: IssueDetails = {
  ...issue,
  blocked_by: ["CORE-3"],
  needs: ["CORE-3"],
  blocks: ["CORE-5"],
  parent: "CORE-2",
};

const LINKED: IssueDetails = {
  ...issue,
  external_links: [
    { kind: "github_pr", url: "https://github.com/acme/web/pull/7" },
    { url: "https://github.com/acme/web/issues/8" },
  ],
};

interface DrawerCall {
  readonly cause: MarginDrawerCause;
  readonly open: boolean;
}

function refusalPanel(calls: DrawerCall[]) {
  return function RefusalPanel({
    issue: details,
    state,
  }: {
    issue: IssueDetails;
    state: UserState | undefined;
  }): ReactNode {
    const [open, setOpen] = useState(true);
    const [box, setBox] = useState<HTMLElement | null>(null);
    const [editingField, setEditingField] = useState<IssueField | null>(null);
    const writes = useIssueHeaderWrites(details, stateForIssue(state, details.key));
    const drawer: MarginDrawer = {
      closedByReader: () => false,
      open,
      setOpen: (next, cause) => {
        calls.push({ cause, open: next });
        setOpen(next);
      },
      setPage: () => undefined,
    };
    return (
      <MarginSlotProvider drawer={drawer}>
        <button onClick={() => drawer.setOpen(false, "reader")} type="button">
          Close Details
        </button>
        <aside hidden={!open} ref={setBox} {...{ [DETAILS_ATTRIBUTE]: "" }}>
          <IssuePropertyGroups
            documentArtifact={primarySpec(details)}
            drawerBox={box}
            editingField={editingField}
            isClosed={details.closed_at !== null}
            issue={details}
            onEditingField={setEditingField}
            state={state}
            writes={writes}
          />
        </aside>
      </MarginSlotProvider>
    );
  };
}

const REFUSED_WRITES: readonly (readonly [
  DetailsRow,
  PropertyGroupName,
  (user: UserEvent) => Promise<void>,
  (() => () => void)?,
])[] = [
  [
    "route",
    "people",
    async (user) => {
      await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
      await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
      await user.paste(ROLE_ROUTE);
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    },
  ],
  [
    "parent",
    "where",
    async (user) => {
      await user.click(
        within(await waitFor(() => rowAt("parent"))).getByRole("button", {
          name: CONTROL_LABELS.set_parent,
        })
      );
      await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
      await user.paste("CORE-9");
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));
    },
  ],
  [
    "due-date",
    "where",
    async (user) => {
      await user.click(await screen.findByRole("button", { name: dueDateTextName(null) }));
      await user.click(await screen.findByLabelText(dueDateControlName("CORE-1")));
      await user.paste("2026-12-10");
      await user.keyboard("{Enter}");
    },
  ],
  [
    "repository",
    "code",
    async (user) => {
      await user.click(
        await screen.findByRole("button", {
          name: repoTextControlName("CORE-1", { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
        })
      );
      await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
      await user.paste("acme/web");
      await user.keyboard("{Enter}");
    },
  ],
  [
    "advances",
    "where",
    async (user) => {
      await toggleEvals(
        user,
        await screen.findByRole("button", { name: addPriorityControlName("CORE-1") })
      );
    },
    () => {
      const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
      return () => priorities.mockRestore();
    },
  ],
  [
    "components",
    "code",
    async (user) => {
      await user.click(
        await screen.findByRole("button", {
          name: componentsControlName("CORE-1", {
            components: issue.components,
            saving: false,
            words: CONTROL_NAME_WORDS,
          }),
        })
      );
      await user.click(
        await screen.findByRole("option", { name: "dispatch-server · Dispatch server" })
      );
      act(() => screen.getByRole("combobox", { name: "Search components" }).focus());
      await user.keyboard("{Escape}");
    },
    () => {
      const reads = [
        spyOn(api, "listProjectArchitectureSources").mockResolvedValue([architectureSource]),
        spyOn(api, "getArchitecture").mockResolvedValue(architecture),
      ];
      return () => {
        for (const read of reads) read.mockRestore();
      };
    },
  ],
];

test.each(REFUSED_WRITES)(
  "a %s refusal that lands after the reader closed Details opens it once, with the row's group unfolded, and a later close stays",
  async (row, group, start, reads) => {
    const user = userEvent.setup();
    const { getIssue, patchIssue, restore } = stubIssueApi();
    const stopReads = reads?.();
    const held = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => held.promise);
    const calls: DrawerCall[] = [];
    const { queryClient, unmount } = renderDetails(
      undefined,
      undefined,
      detailsQueryClient(),
      refusalPanel(calls)
    );
    const drawer = () => document.querySelector(`aside[${DETAILS_ATTRIBUTE}]`);
    const refusals = () => calls.filter(({ cause }) => cause === "refusal");

    try {
      await start(user);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      await user.click(groupFold(group));
      expect(groupFold(group)).toHaveAttribute("aria-expanded", "false");
      await user.click(screen.getByRole("button", { name: "Close Details" }));
      expect(drawer(), "the reader's close left Details open").toHaveAttribute("hidden");

      await act(async () =>
        held.reject(new ApiError(400, { code: "INVALID_ISSUE", error: "refused" }))
      );
      await waitFor(() =>
        expect(refusals(), "the refusal did not open Details").toEqual([
          { cause: "refusal", open: true },
        ])
      );
      expect(drawer(), "Details is still shut after the refusal opened it").not.toHaveAttribute(
        "hidden"
      );
      expect(groupFold(group), "the refusal left the row's group folded").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      expect(
        within(rowAt(row)).getByRole("alert"),
        "the row does not say the refusal"
      ).toBeVisible();

      await user.click(screen.getByRole("button", { name: "Close Details" }));
      drawIssue(getIssue, queryClient, { ...issue });
      await settleReads();
      expect(drawer(), "the standing refusal opened Details again").toHaveAttribute("hidden");
      expect(refusals(), "the refusal opened Details more than once").toHaveLength(1);
    } finally {
      unmount();
      stopReads?.();
      restore();
      window.localStorage.removeItem(FOLDS);
    }
  }
);

test.each([...READ_GATES])(
  "the titles of the parent, the blockers and Blocks are not read %s, and are read once when Details opens, Where it sits unfolds and the first paint is done",
  async (gate) => {
    const user = userEvent.setup();
    const { getIssue, restore } = stubIssueApi();
    getIssue.mockResolvedValue(RELATED);
    const titles = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
    const gated = renderGated("where", gate);

    try {
      await waitFor(() => detailsRow(PROPERTY_LABELS.blocks));
      await settleReads();
      expect(titles, `the titles were read ${gate}`).not.toHaveBeenCalled();

      await gated.lift(user);
      await waitFor(() => expect(titles, "the titles were not read").toHaveBeenCalledTimes(1));
      await settleReads();
      expect(titles, "the titles were read more than once").toHaveBeenCalledTimes(1);
      expect(
        [...(titles.mock.calls[0]?.[0] ?? [])].sort(),
        "one read did not hold the parent, the blocker and the issue that waits"
      ).toEqual(
        ["CORE-2", "CORE-3", "CORE-5"].map((key) => buildDispatchReference({ key, kind: "issue" }))
      );
    } finally {
      gated.restore();
      titles.mockRestore();
      restore();
    }
  }
);

test.each([...READ_GATES])(
  "GitHub is not read for the links %s, and each link is read once when Details opens, Code unfolds and the first paint is done",
  async (gate) => {
    const user = userEvent.setup();
    const { getIssue, restore } = stubIssueApi();
    getIssue.mockResolvedValue(LINKED);
    const githubRest = spyOn(api, "githubRest").mockImplementation(
      async () =>
        new Response(JSON.stringify({ state: "open", title: "Ship the web app" }), {
          headers: { "Content-Type": "application/json" },
        })
    );
    const gated = renderGated("code", gate);

    try {
      await waitFor(() => detailsRow(PROPERTY_LABELS.pull_request));
      await settleReads();
      expect(githubRest, `GitHub was read for the links ${gate}`).not.toHaveBeenCalled();

      await gated.lift(user);
      await waitFor(() =>
        expect(
          githubRest.mock.calls.map(([path]) => path).sort(),
          "each link was not read"
        ).toEqual(["repos/acme/web/issues/8", "repos/acme/web/pulls/7"])
      );
      await settleReads();
      expect(githubRest, "a link was read more than once").toHaveBeenCalledTimes(2);
    } finally {
      gated.restore();
      githubRest.mockRestore();
      restore();
    }
  }
);

test("a pull request's address stored as a plain link is drawn under Pull requests, not Links", async () => {
  const address = "https://github.com/acme/web/pull/9";
  const notes = "https://example.com/notes";
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    external_links: [
      { kind: "url", url: address },
      { kind: "url", url: notes },
    ],
  });
  const githubRest = spyOn(api, "githubRest").mockImplementation(
    async () =>
      new Response(JSON.stringify({ state: "open", title: "Ship the web app" }), {
        headers: { "Content-Type": "application/json" },
      })
  );
  const view = renderDetails(undefined, OPEN_DRAWER);

  try {
    const pullRequests = await drawnRow(PROPERTY_LABELS.pull_request);
    await waitFor(() =>
      expect(
        within(pullRequests).getByRole("link"),
        "the pull request was not drawn under Pull requests"
      ).toHaveAttribute("href", address)
    );
    expect(
      within(detailsRow(PROPERTY_LABELS.external_links))
        .getAllByRole("link")
        .map((link) => link.getAttribute("href"))
    ).toEqual([notes]);
  } finally {
    view.unmount();
    githubRest.mockRestore();
    restore();
  }
});

test("Review reads the reader's unread replies only once Details is open, Review is unfolded and the first paint is done", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const replies = spyOn(api, "listMyReplies").mockResolvedValue({
    as_of: "",
    limit: 0,
    offset: 0,
    rows: [],
    total: 0,
  });

  try {
    for (const gate of READ_GATES) {
      replies.mockClear();
      const gated = renderGated("review", gate);
      try {
        await waitFor(() => groupFold("review"));
        await settleReads();
        expect(replies, `Review read the unread replies ${gate}`).not.toHaveBeenCalled();

        await gated.lift(user);
        await waitFor(() =>
          expect(
            replies,
            `Review did not read the unread replies once the reader lifted "${gate}"`
          ).toHaveBeenCalledTimes(1)
        );
        await settleReads();
        expect(
          replies,
          `Review read the unread replies more than once after "${gate}"`
        ).toHaveBeenCalledTimes(1);
      } finally {
        gated.restore();
      }
    }
  } finally {
    replies.mockRestore();
    restore();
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

test("the issues an issue waits on are drawn from its needs, and from blocked_by where it holds no needs", async () => {
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();

  try {
    await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) });
    drawIssue(getIssue, queryClient, { ...issue, blocked_by: null, needs: ["CORE-2"] });
    await screen.findByRole("button", { name: blockedByControlName("CORE-1", 1) });
    within(detailsRow(PROPERTY_LABELS.blocked_by)).getByRole("link", {
      name: issueLinkName("CORE-2"),
    });

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3"], needs: null });
    await waitFor(() =>
      within(detailsRow(PROPERTY_LABELS.blocked_by)).getByRole("link", {
        name: issueLinkName("CORE-3"),
      })
    );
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

test("on a closed issue, leaving the blocked-by editor hands the focus to the first issue it waits on, else to Where it sits' heading", async () => {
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
      "Escape in the blocked-by editor of a closed issue that waits on none did not give the focus to Where it sits' heading"
    ).toBe(groupFold("where"));

    drawIssue(getIssue, queryClient, { ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 1) })
    );
    await screen.findByLabelText("Issues CORE-1 waits on");
    drawIssue(getIssue, queryClient, { ...closedIssue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
    await user.keyboard("{Escape}");
    expect(
      document.activeElement,
      "Escape in the blocked-by editor of a closed issue did not give the focus to the first issue it waits on"
    ).toBe(
      within(detailsRow(PROPERTY_LABELS.blocked_by)).getByRole("link", {
        name: issueLinkName("CORE-3"),
      })
    );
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
      saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] }));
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
    saving.resolve(narrowIssue({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] }));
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

// If this test fails because it is brittle, delete it.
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

test("Details' Blocks is read again when another issue starts waiting on this one", async () => {
  const { getIssue, restore } = stubIssueApi();
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-5": "Ship the release" })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.blocks)).toHaveTextContent(CONTROL_LABELS.none)
    );
    const reads = getIssue.mock.calls.length;

    getIssue.mockResolvedValue({ ...issue, blocks: ["CORE-5"] });
    await act(async () => {
      refreshQueries(
        queryClient,
        eventRefreshTargets(waiterUpdated("CORE-5", "Ship the release", ["blocked_by"], 4), "alice")
      );
    });

    await waitFor(() =>
      expect(
        getIssue.mock.calls.length,
        "CORE-1, whose read holds Blocks, was not read again on CORE-5's event"
      ).toBeGreaterThan(reads)
    );
    const row = detailsRow(PROPERTY_LABELS.blocks);
    expect(
      await within(row).findByRole("link", { name: issueLinkName("CORE-5") }),
      "Blocks does not draw the issue that started waiting on CORE-1"
    ).toHaveAttribute("href", "/issues/CORE-5");
    await waitFor(() => expect(row).toHaveTextContent("Ship the release"));
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("Details' Blocks draws the new title of an issue that waits on this one once it is renamed", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocks: ["CORE-5"] });
  let title = "Ship the release";
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) =>
    issueNames(refs, { "CORE-5": title })
  );
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.blocks));
    await within(row).findByRole("link", { name: issueLinkName("CORE-5") });
    await waitFor(() => expect(row).toHaveTextContent("Ship the release"));

    title = "Ship the second release";
    await act(async () => {
      refreshQueries(
        queryClient,
        eventRefreshTargets(waiterUpdated("CORE-5", title, ["title"], 5), "alice")
      );
    });

    await waitFor(() =>
      expect(row, "Blocks keeps the old title of CORE-5 after its rename").toHaveTextContent(
        "Ship the second release"
      )
    );
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("Details' Blocks keeps the titles it drew while the names read of a changed set is out, until that read fails", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocks: ["CORE-5"] });
  const waiter = buildDispatchReference({ key: "CORE-5", kind: "issue" });
  const newcomer = buildDispatchReference({ key: "CORE-6", kind: "issue" });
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

    drawIssue(getIssue, queryClient, { ...issue, blocks: ["CORE-5", "CORE-6"] });
    await blocksRow().findByRole("link", { name: issueLinkName("CORE-6") });
    await waitFor(() => expect(titleReads(titles, newcomer)).toBe(1));
    expect(
      detailsRow(PROPERTY_LABELS.blocks),
      "Blocks drew CORE-5 by its key alone while the names read of the new set is out"
    ).toHaveTextContent("Ship the release");

    await act(async () => held.reject(readFailure()));
    const retry = await blocksRow().findByRole("button", { name: TITLES_RETRY });
    expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_NOT_LOADED);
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
    restore();
  }
});

test("Blocked by keeps the titles it drew while the names read of a changed list is out", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const added = buildDispatchReference({ key: "CORE-4", kind: "issue" });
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

    drawIssue(getIssue, queryClient, {
      ...issue,
      blocked_by: ["CORE-3", "CORE-4"],
      needs: ["CORE-3", "CORE-4"],
    });
    await blockedBy().findByRole("link", { name: issueLinkName("CORE-4") });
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
    restore();
  }
});

test("a refresh of the titles that fails over the answer Details holds keeps the titles drawn and says they were not refreshed", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    blocked_by: ["CORE-3"],
    blocks: ["CORE-5"],
    needs: ["CORE-3"],
  });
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
    const refreshed = queryClient.getQueryState(
      referenceTargetsQuery(
        ["CORE-3", "CORE-5"].map((key) => buildDispatchReference({ key, kind: "issue" }))
      ).queryKey
    );
    expect(
      [refreshed?.status, refreshed?.data !== undefined],
      "the titles read was not refreshed with a failure over the answer it holds"
    ).toEqual(["error", true]);

    const line = await within(detailsRow(PROPERTY_LABELS.blocks)).findByRole("alert");
    expect(
      line,
      "the titles line does not say the titles drawn are the last loaded"
    ).toHaveTextContent(TITLES_NOT_REFRESHED);
    expect(
      within(detailsRow(PROPERTY_LABELS.blocked_by)).getByRole("alert"),
      "Blocked by does not say that its titles drawn are the last loaded"
    ).toHaveTextContent(TITLES_NOT_REFRESHED);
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
    restore();
  }
});

test("Blocked by and Blocks draw each issue as a link named by its key, after its status as an image named by the status word, with its title and no title attribute", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    blocked_by: ["CORE-3"],
    blocks: ["CORE-5"],
    needs: ["CORE-3"],
  });
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: (
      issueNames(refs, { "CORE-3": "Fix the build", "CORE-5": "Ship the release" }).targets ?? []
    ).map((target) => ({
      ...target,
      status: target.name === "Fix the build" ? "todo" : "in_progress",
    })),
  }));
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    for (const [label, key, status, title] of [
      [PROPERTY_LABELS.blocked_by, "CORE-3", "Todo", "Fix the build"],
      [PROPERTY_LABELS.blocks, "CORE-5", "In progress", "Ship the release"],
    ] as const) {
      await waitFor(() => expect(detailsRow(label)).toHaveTextContent(title));
      const line = within(detailsRow(label)).getByRole("link", { name: key }).parentElement;
      if (line === null) throw new Error(`${label} draws ${key} in no line`);
      expect(
        within(line).getByRole("img", { name: status }),
        `${label}: ${key} draws its status as no image`
      ).toBeInTheDocument();
      expect(line, `${label}: ${key} draws no title`).toHaveTextContent(title);
      expect(
        detailsRow(label).querySelectorAll("[title]"),
        `${label} carries a title`
      ).toHaveLength(0);
    }
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test.each([
  ["no route and no claim", { claim: null, route: null }, STATE_LINES.route_goes_to_spec],
  ["a claim", { claim: sessionClaim, route: null }, STATE_LINES.route_claim_copy],
  [
    "a claim and a route",
    { claim: sessionClaim, route: "role:reviewer" },
    STATE_LINES.route_claim_copy,
  ],
  ["a route and no claim", { claim: null, route: "role:reviewer" }, null],
] as const)("with %s, Messages go to says where a person's comment goes", async (_, read, line) => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, ...read });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() => expect(detailsRow(PROPERTY_LABELS.route)).toBeDefined());
    await waitFor(() =>
      expect(detailsRow(PROPERTY_LABELS.claim)).toHaveTextContent(
        read.claim === null ? CONTROL_LABELS.none : /\S/
      )
    );
    const said = [STATE_LINES.route_goes_to_spec, STATE_LINES.route_claim_copy].filter((words) =>
      detailsRow(PROPERTY_LABELS.route).textContent?.includes(words)
    );
    expect(said, "Messages go to says the wrong line").toEqual(line === null ? [] : [line]);
  } finally {
    unmount();
    restore();
  }
});

test("a read that fails again in the same words is said again, while Retry keeps the focus", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const retried = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);
  const stopBlurring = emulateChromiumFocusFixup();
  const blockedByRow = () => within(detailsRow(PROPERTY_LABELS.blocked_by));

  try {
    await screen.findByRole("link", { name: issueLinkName("CORE-3") });
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(1));
    const failed = await blockedByRow().findByRole("alert");
    const retry = blockedByRow().getByRole("button", { name: TITLES_RETRY });

    titles.mockImplementationOnce(() => retried.promise);
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(retry).toHaveAttribute("aria-disabled", "true"));
    await act(async () => retried.reject(readFailure()));
    await waitFor(() =>
      expect(retry, "Retry still refuses a press after the read failed again").not.toHaveAttribute(
        "aria-disabled"
      )
    );

    const failedAgain = blockedByRow().getByRole("alert");
    expect(failedAgain).toHaveTextContent(TITLES_NOT_LOADED);
    expect(
      failedAgain,
      "the second failure's words were not drawn afresh in the alert, so a screen reader would not say them"
    ).not.toBe(failed);
    expect(
      blockedByRow().getByRole("button", { name: TITLES_RETRY }),
      "the line came back with another Retry"
    ).toBe(retry);
    expect(document.activeElement, "Retry lost the focus when the read failed again").toBe(retry);
  } finally {
    stopBlurring();
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("Blocks says the titles it could not read, and its Retry draws them and hands the focus to the first issue", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocks: ["CORE-5"] });
  const waiter = buildDispatchReference({ key: "CORE-5", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockRejectedValueOnce(readFailure());
  const answered = Promise.withResolvers<ReferenceTargets>();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER, detailsQueryClient(), KeptDetails);
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() => blocksRow().getByRole("button", { name: TITLES_RETRY }));
    expect(blocksRow().getByRole("alert")).toHaveTextContent(TITLES_NOT_LOADED);
    expect(
      blocksRow().getByRole("link", { name: issueLinkName("CORE-5") }),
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
    await settleFocus();
    expect(
      document.activeElement,
      "the titles answered, and the focus fell to the page rather than to the first issue Blocks draws"
    ).toBe(blocksRow().getByRole("link", { name: "CORE-5" }));
  } finally {
    unmount();
    titles.mockRestore();
    restore();
  }
});

test("the titles' Retry whose read failed again leaves its focus on the page's body when the titles answer later on an event", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    blocked_by: ["CORE-3"],
    blocks: ["CORE-5"],
    needs: ["CORE-3"],
  });
  const titles = spyOn(api, "getReferenceTargets")
    .mockRejectedValueOnce(readFailure())
    .mockRejectedValueOnce(readFailure());
  const { queryClient, unmount } = renderDetails(
    undefined,
    OPEN_DRAWER,
    detailsQueryClient(),
    KeptDetails
  );
  const blocksRow = () => within(detailsRow(PROPERTY_LABELS.blocks));

  try {
    const retry = await waitFor(() => blocksRow().getByRole("button", { name: TITLES_RETRY }));
    act(() => retry.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(titles).toHaveBeenCalledTimes(2));
    await waitFor(() =>
      expect(retry, "Retry still refuses a press after the read failed again").not.toHaveAttribute(
        "aria-disabled"
      )
    );
    expect(document.activeElement, "Retry lost the focus when its read failed again").toBe(retry);

    await act(() => queryClient.refetchQueries({ queryKey: ["reference-targets"] }));
    await waitFor(() =>
      expect(
        blocksRow().queryByRole("alert"),
        "the titles answered, but Blocks still says they failed"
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
    restore();
  }
});

const MANY = 2 * PAGE_SIZE + 5;

const GROUP_PAGE = 10;

const GROUP_MANY = 2 * GROUP_PAGE + 5;

function numbered(stem: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) => `${stem}${String(index + 1).padStart(2, "0")}`
  );
}

const MANY_ENTRIES: IssueDetails = {
  ...withNotes(GROUP_MANY - 1),
  advances: numbered("priority-", GROUP_MANY).map((id, index) => ({
    id,
    inherited: index >= MAX_ISSUE_ADVANCES,
  })),
  blocked_by: keysFrom2(GROUP_MANY),
  blocks: keysFrom2(GROUP_MANY),
  components: {
    ids: numbered("panel-", 15),
    inherited_from: null,
    mode: "explicit",
    reason: null,
    unknown: numbered("retired-", GROUP_MANY - 15),
  },
  external_links: [
    ...numbered("", GROUP_MANY).map((number) => ({
      kind: "github_pr" as const,
      url: `https://github.com/acme/web/pull/${number}`,
    })),
    ...numbered("", GROUP_MANY).map((number) => ({
      url: `https://github.com/acme/web/issues/${number}`,
    })),
  ],
  needs: keysFrom2(GROUP_MANY),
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
  const stubs = [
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
  readonly total: number;
}

const PAGED_LISTS: readonly (readonly [string, number, PagedList])[] = [
  [
    "Components, the retired ones after the live ones",
    GROUP_PAGE,
    {
      box: () => detailsRow(PROPERTY_LABELS.components),
      entries: () => drawnChips("issue-components"),
      total: GROUP_MANY,
    },
  ],
  [
    "Pinned, the history's lines after the comments",
    PAGE_SIZE,
    {
      box: () => screen.getByRole("region", { name: CONTROL_LABELS.pinned }),
      entries: () =>
        within(screen.getByRole("region", { name: CONTROL_LABELS.pinned })).getAllByRole(
          "listitem"
        ),
      total: MANY,
    },
  ],
];

test.each(PAGED_LISTS)(
  "%s: %d entries at a time under Show more, which says how many are left, moves the focus to the first entry it drew and goes at the end",
  async (_name, page, list) => {
    const user = userEvent.setup();
    const restoreReads = stubManyEntries();
    const { unmount } = renderDetails(undefined, OPEN_DRAWER);

    try {
      await waitFor(() =>
        expect(list.entries(), `the list does not draw its first ${page} entries`).toHaveLength(
          page
        )
      );
      const more = within(list.box()).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(list.total - page));

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries(), `Show more did not draw the next ${page} entries`).toHaveLength(
        2 * page
      );
      expect(more.textContent).toBe(showMoreName(list.total - 2 * page));
      expect(
        list.entries()[page]?.contains(document.activeElement),
        "Show more did not move the focus to the first entry it drew"
      ).toBe(true);

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(list.entries()).toHaveLength(list.total);
      expect(more.isConnected, "Show more stayed once every entry was drawn").toBe(false);
      expect(
        list.entries()[2 * page]?.contains(document.activeElement),
        "Show more went with the last entries and did not move the focus to the first it drew"
      ).toBe(true);
    } finally {
      unmount();
      restoreReads();
    }
  }
);

const PAGED_ROWS: readonly (readonly [string, (user: UserEvent) => Promise<HTMLElement>])[] = [
  [PROPERTY_LABELS.advances, () => drawnRow(PROPERTY_LABELS.advances)],
  [PROPERTY_LABELS.blocks, () => drawnRow(PROPERTY_LABELS.blocks)],
  [PROPERTY_LABELS.blocked_by, () => drawnRow(PROPERTY_LABELS.blocked_by)],
  [PROPERTY_LABELS.pull_request, () => drawnRow(PROPERTY_LABELS.pull_request)],
  [PROPERTY_LABELS.external_links, () => drawnRow(PROPERTY_LABELS.external_links)],
  [PROPERTY_LABELS.files, (user) => openFiles(user, GROUP_MANY)],
];

test.each(PAGED_ROWS)(
  "%s: 10 entries at a time under Show more, which says how many are left, moves the focus to the first entry it drew and goes at the end",
  async (_label, opened) => {
    const user = userEvent.setup();
    const restoreReads = stubManyEntries();
    const { unmount } = renderDetails(undefined, OPEN_DRAWER);

    try {
      const box = await opened(user);
      const entries = () => within(box).getAllByRole("link");
      await waitFor(() =>
        expect(entries(), "the list does not draw its first 10 entries").toHaveLength(GROUP_PAGE)
      );
      const more = within(box).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent).toBe(showMoreName(GROUP_MANY - GROUP_PAGE));

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(entries(), "Show more did not draw the next 10 entries").toHaveLength(2 * GROUP_PAGE);
      expect(more.textContent).toBe(showMoreName(GROUP_MANY - 2 * GROUP_PAGE));
      expect(
        entries()[GROUP_PAGE]?.contains(document.activeElement),
        "Show more did not move the focus to the first entry it drew"
      ).toBe(true);

      act(() => more.focus());
      await user.keyboard("{Enter}");
      expect(entries()).toHaveLength(GROUP_MANY);
      expect(more.isConnected, "Show more stayed once every entry was drawn").toBe(false);
      expect(
        entries()[2 * GROUP_PAGE]?.contains(document.activeElement),
        "Show more went with the last entries and did not move the focus to the first it drew"
      ).toBe(true);
    } finally {
      unmount();
      restoreReads();
    }
  }
);

test("in Details, a window focus past 30 s reads no title of the issues it waits on or that wait on it, and no project, again", async () => {
  const { getIssue, getMyState, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    blocked_by: ["CORE-3"],
    blocks: ["CORE-12"],
    needs: ["CORE-3"],
  });
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const waiter = buildDispatchReference({ key: "CORE-12", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
  const client = appClient();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER, client);

  try {
    await waitFor(() => {
      expect(titleReads(titles, blocker)).toBe(1);
      expect(titleReads(titles, waiter)).toBe(1);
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
      titleReads(titles, waiter),
      "a window focus read the titles of the issues that wait on this one again"
    ).toBe(1);
    expect(api.listProjects, "a window focus read the projects again").toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    titles.mockRestore();
    restore();
    restoreWindowFocus();
  }
});

const noLivePriorities = prioritiesAnswer([], {
  empty: "No priority is live now, so the list is empty.",
});

const oneLivePriority = prioritiesAnswer(
  [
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
  { empty: "" }
);

test("Advances opens the priorities' picker with the focus in its search box, and Escape gives the focus back and writes nothing", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue({
    ...issue,
    advances: [],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    needs: ["CORE-3"],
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
    await screen.findByRole("link", { name: issueLinkName("CORE-3") });
    await user.click(
      within(detailsRow(PROPERTY_LABELS.advances)).getByRole("button", {
        name: addPriorityControlName("CORE-1"),
      })
    );
    expect(
      await screen.findByRole("combobox", { name: CONTROL_LABELS.priority_to_advance }),
      "Advances' add control opened no priorities' picker"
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

const advancesOnly: IssueDetails = {
  ...issue,
  advances: [],
  assignee: "alice",
  blocked_by: ["CORE-3"],
  needs: ["CORE-3"],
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

test("the first priority added keeps the focus on Advances' trigger, which then edits the priorities", async () => {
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
      expect(document.activeElement, "the add went out, and the trigger lost the focus").toBe(
        screen.queryByRole("button", {
          name: savingPriorityTriggerName("CORE-1", CONTROL_NAME_WORDS),
        })
      )
    );
    await act(async () =>
      reread.resolve({ ...advancesOnly, advances: [{ id: "evals-now", inherited: false }] })
    );
    const trigger = await waitFor(advancesRowTrigger);
    expect(trigger, "Advances drew its trigger anew as the first priority landed").toBe(control);
    expect(
      document.activeElement,
      "the first priority landed, and the focus fell to the page rather than to Advances' trigger"
    ).toBe(trigger);
    expect(patchIssue, "other than one write went out").toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

function advancesLinks(): readonly HTMLElement[] {
  return within(detailsRow(PROPERTY_LABELS.advances)).queryAllByRole("link");
}

test("removing the last priority keeps the focus on Advances' trigger, which then adds a priority", async () => {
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
    expect(trigger, "the trigger took a press again before the new read was drawn").toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(document.activeElement, "the trigger lost the focus before the read was drawn").toBe(
      trigger
    );
    await act(async () => reread.resolve(advancesOnly));
    await waitFor(() =>
      expect(
        advancesLinks(),
        "the issue advances nothing, and Advances still draws a priority"
      ).toHaveLength(0)
    );
    expect(
      screen.getByRole("button", { name: addPriorityControlName("CORE-1") }),
      "Advances drew its add control anew as the last priority went"
    ).toBe(trigger);
    expect(trigger, "Advances' add control is disabled on an open issue").toHaveProperty(
      "disabled",
      false
    );
    expect(
      document.activeElement,
      "the last priority went, and the focus fell to the page rather than to Advances' trigger"
    ).toBe(trigger);
    expect(patchIssue, "other than one write went out").toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

test("the last priority removed by a write that may have been made keeps the focus on Advances' trigger, which adds a priority once a read draws none", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue(advancingEvals(4));
  patchIssue
    .mockImplementationOnce((_key, _input, bounds) => {
      bounds.sent?.({ method: "PATCH", path: "/api/v1/issues/CORE-1" });
      return Promise.reject(
        new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
      );
    })
    .mockRejectedValueOnce(refusedBeforeItsKey());
  const { queryClient, unmount } = renderDetails();
  try {
    const trigger = await waitFor(advancesRowTrigger);
    await toggleEvals(user, trigger);
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(2), { timeout: 5_000 });
    await waitFor(() =>
      expect(
        queryClient.getMutationCache().getAll().at(-1)?.state.status,
        "the removal ended without Dispatch's verdict"
      ).toBe("error")
    );
    await waitFor(() =>
      expect(
        trigger,
        "the trigger still refuses a press after its write ended"
      ).not.toHaveAttribute("aria-disabled")
    );
    expect(document.activeElement, "the trigger lost the focus before the read was drawn").toBe(
      trigger
    );

    drawIssue(getIssue, queryClient, { ...advancesOnly, advances_revision: 5 });
    await waitFor(() =>
      expect(
        advancesLinks(),
        "the issue advances nothing, and Advances still draws a priority"
      ).toHaveLength(0)
    );
    await settleFocus();
    const add = screen.getByRole("button", { name: addPriorityControlName("CORE-1") });
    expect(add, "Advances drew its add control anew as the last priority went").toBe(trigger);
    expect(
      document.activeElement === add,
      `Focus was ${document.activeElement?.getAttribute("aria-label") ?? document.activeElement?.tagName}`
    ).toBe(true);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

function advancingEvals(revision: number): IssueDetails {
  return {
    ...advancesOnly,
    advances: [{ id: "evals-now", inherited: false }],
    advances_revision: revision,
  };
}

test("the last priority removed keeps the focus on Advances' trigger, which adds a priority once a read after the settled write draws none", async () => {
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
    expect(document.activeElement, "the trigger lost the focus before the read was drawn").toBe(
      trigger
    );

    drawIssue(getIssue, queryClient, removed);
    await waitFor(() =>
      expect(
        advancesLinks(),
        "the issue advances nothing, and Advances still draws a priority"
      ).toHaveLength(0)
    );
    await settleFocus();
    const add = screen.getByRole("button", { name: addPriorityControlName("CORE-1") });
    expect(add, "Advances drew its add control anew as the last priority went").toBe(trigger);
    expect(
      document.activeElement,
      "the reader's own removal was drawn after its write settled, and the focus fell to the page rather than to Advances' trigger"
    ).toBe(add);
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

// If this test fails because it is brittle, delete it.
test("a write elsewhere that fills Advances to the cap leaves the focus on Advances' trigger, whose picker then refuses one priority more", async () => {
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
    const trigger = await waitFor(advancesRowTrigger);
    await settleFocus();
    expect(trigger, "Advances drew its trigger anew as the priorities came in").toBe(control);
    expect(
      document.activeElement,
      "Advances filled to the cap, and its trigger lost the focus though the reader pressed nothing"
    ).toBe(trigger);

    await user.click(trigger);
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

test("Repository's None on an empty repository row opens the box, with the focus in it", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const listProjects = spyOn(api, "listProjects").mockImplementation(
    () => new Promise(() => undefined)
  );
  getIssue.mockResolvedValue({
    ...issue,
    advances: [{ id: "PRI-7", inherited: false }],
    assignee: "alice",
    blocked_by: ["CORE-3"],
    needs: ["CORE-3"],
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
    await screen.findByRole("link", { name: issueLinkName("CORE-3") });
    await waitFor(() => expect(priorities).toHaveBeenCalled());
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
    await user.click(none);
    const box = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await waitFor(() =>
      expect(box, "Repository's None put no focus in the repository's box").toHaveFocus()
    );
    expect(none, "Repository's None stayed drawn beside the box").not.toBeInTheDocument();
  } finally {
    unmount();
    listProjects.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

test("Repository's text on a row that inherits its repository opens the box, which keeps a refused name", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue({
    ...advancesOnly,
    advances: [{ id: "PRI-7", inherited: false }],
    repo: null,
    resolved_repo: "acme/web",
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByRole("link", { name: issueLinkName("CORE-3") });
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
    await user.click(text);
    const box = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await waitFor(() =>
      expect(box, "Repository's text put no focus in the repository's box").toHaveFocus()
    );
    expect(text, "Repository's text stayed drawn beside the box").not.toBeInTheDocument();

    await user.paste("acme");
    await user.click(detailsRow(PROPERTY_LABELS.repository));
    expect(box, "the box holds no refused name").toHaveAttribute("aria-invalid", "true");
    expect(box, "the box was taken off the page with its refused name").toBeInTheDocument();
    expect(box, "the refused name left the box").toHaveValue("acme");
  } finally {
    unmount();
    priorities.mockRestore();
    restore();
  }
});

const { happyDOM } = window as unknown as {
  happyDOM: { setViewport(size: { width: number }): void };
};

function OpenDetails(): ReactNode {
  const details = useMarginDrawer();
  return (
    <button onClick={() => details?.setOpen(true, "reader")} type="button">
      Open Details
    </button>
  );
}

test("a repository typed in Details keeps its words, its selection and the focus while Details moves into the dock at 1280 px and out of it", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const typedIssue = { ...advancesOnly, repo: null, resolved_repo: "acme/web" };
  getIssue.mockResolvedValue(typedIssue);
  const width = window.innerWidth;
  happyDOM.setViewport({ width: 1279 });
  const queryClient = detailsDrawerClient();
  queryClient.setQueryData(issueQuery("CORE-1").queryKey, typedIssue);
  queryClient.setQueryData(legionIssueQuery("CORE-1").queryKey, {
    ...configuredFalse,
    issue: "CORE-1",
    project: "CORE",
  });
  const { unmount } = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <ReferenceNamesProvider>
          <FollowingReaderActsProvider>
            <NoTooltips>
              <DetailsDrawerShell docked>
                <OpenDetails />
                <DetailsDrawerPane>
                  <CachedIssue>
                    {(details, state) => <Details issue={details} state={state} />}
                  </CachedIssue>
                </DetailsDrawerPane>
              </DetailsDrawerShell>
            </NoTooltips>
          </FollowingReaderActsProvider>
        </ReferenceNamesProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    await user.click(screen.getByRole("button", { name: "Open Details" }));
    const shell = screen.getByTestId("desktop-margin-shell");
    expect(shell, "Details was docked at 1279 px").not.toHaveAttribute("data-docked");
    const text = await within(detailsRow(PROPERTY_LABELS.repository)).findByRole("button", {
      name: repoTextControlName("CORE-1", { resolvedRepo: "acme/web", words: CONTROL_NAME_WORDS }),
    });
    await user.click(text);
    const box = await screen.findByRole("combobox", { name: repoControlName("CORE-1") });
    await waitFor(() => expect(box, "Repository's text put no focus in its box").toHaveFocus());
    await user.keyboard("acme/wid");
    act(() => (box as HTMLInputElement).setSelectionRange(2, 5));

    for (const [to, docked] of [
      [1280, true],
      [1279, false],
    ] as const) {
      act(() => {
        happyDOM.setViewport({ width: to });
        window.dispatchEvent(new Event("resize"));
      });
      await waitFor(() =>
        expect(shell.hasAttribute("data-docked"), `at ${to} px Details did not move`).toBe(docked)
      );
      expect(box, `at ${to} px the move took the repository's box away`).toBeInTheDocument();
      expect(box, `at ${to} px the move lost the typed words`).toHaveValue("acme/wid");
      expect(box, `at ${to} px the move took the focus out of the box`).toHaveFocus();
      const field = box as HTMLInputElement;
      expect(
        [field.selectionStart, field.selectionEnd],
        `at ${to} px the move lost the selected words`
      ).toEqual([2, 5]);
    }
    expect(patchIssue, "the move wrote the typed repository").not.toHaveBeenCalled();
  } finally {
    unmount();
    happyDOM.setViewport({ width });
    priorities.mockRestore();
    restore();
  }
});

function dueDateTextName(day: string | null): string {
  return dueDateTextControlName("CORE-1", { dueDate: day, words: CONTROL_NAME_WORDS });
}

// If this test fails because it is brittle, delete it.
test("Where it sits draws Advances, Parent, Children, All under it, Due date, Checklist, Blocked by and Blocks in that order", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, due_date: "2026-12-03" });
  const { unmount } = renderDetails();

  try {
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.due_date));
    const group = document.getElementById("issue-property-group-where");
    expect(
      [...(group?.querySelectorAll("[data-details-property]") ?? [])].map((drawn) =>
        drawn.getAttribute("data-details-property")
      ),
      "Where it sits does not draw its rows in the page's order"
    ).toEqual([
      PROPERTY_LABELS.advances,
      PROPERTY_LABELS.parent,
      CONTROL_LABELS.children,
      CONTROL_LABELS.whole_tree,
      PROPERTY_LABELS.due_date,
      PROPERTY_LABELS.tasks,
      PROPERTY_LABELS.blocked_by,
      PROPERTY_LABELS.blocks,
    ]);
    expect(
      within(row).getByRole("button", { name: dueDateTextName("2026-12-03") })
    ).toHaveTextContent("2026-12-03");
  } finally {
    unmount();
    restore();
  }
});

test("Due date's None on an issue without one opens the box, with the focus in it", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  getIssue.mockResolvedValue({
    ...advancesOnly,
    advances: [{ id: "PRI-7", inherited: false }],
    due_date: null,
  });
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByRole("link", { name: issueLinkName("CORE-3") });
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
    await user.click(none);
    const box = await screen.findByLabelText(dueDateControlName("CORE-1"));
    await waitFor(() => expect(box, "Due date's None put no focus in the date box").toHaveFocus());
    expect(none, "Due date's None stayed drawn beside the box").not.toBeInTheDocument();
  } finally {
    unmount();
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
    await waitFor(() => detailsRow(PROPERTY_LABELS.due_date));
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
  ).toHaveAttribute("data-palette", "page");
}

// If this test fails because it is brittle, delete it.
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

test.each(lateEndings)(
  "a repository pick %s offers its Retry while the issue is open, and says it is closed once it is",
  async (_ending, { end, stopped }) => {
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
      await end(queryClient, patchIssue);
      const row = detailsRow(PROPERTY_LABELS.repository);
      expect(within(row).getByRole("alert").textContent).toBe(
        stoppedWriteNote("the repository of CORE-1", "saved", {
          method: "PATCH",
          stopped,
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
          stopped,
        })
      );
      expect(within(row).queryByRole("button", { name: CONTROL_LABELS.retry })).toBeNull();
    } finally {
      realClock();
      unmount();
      restore();
    }
  }
);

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
              <IssueWritesProvider issue={issue}>
                <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
              </IssueWritesProvider>
            </FollowingReaderActsProvider>
            <MarginBody />
            <DocumentEditor />
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const people = await screen.findByRole("button", { name: PROPERTY_GROUP_NAMES.people });
    expect(
      screen.queryByText("A thread anchored in the document"),
      "Details draws a card of the margin with no document's editor on the page"
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Open the document" }));
    const card = await screen.findByText("A thread anchored in the document");
    expect(
      card.compareDocumentPosition(people) & Node.DOCUMENT_POSITION_FOLLOWING,
      "the margin's own cards are not above Details' groups"
    ).toBeTruthy();

    await user.click(screen.getByRole("button", { name: "Close the document" }));
    await waitFor(() =>
      expect(screen.queryByText("A thread anchored in the document")).not.toBeInTheDocument()
    );
    expect(
      screen.getByRole("button", { name: PROPERTY_GROUP_NAMES.people }),
      "the groups were drawn again when the margin's cards went"
    ).toBe(people);
  } finally {
    view.unmount();
    restore();
  }
});

test("Details keeps its parent editor through a preset switch and drawer close while cache and document context stay live", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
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
        <IssueWritesProvider issue={details}>
          <DetailsSlot issue={details} route={route} />
        </IssueWritesProvider>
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
    await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", {
      name: issueLinkName("CORE-9"),
    });
  } finally {
    view.unmount();
    priorities.mockRestore();
    restore();
  }
});

test.each([...PROPERTY_GROUPS])(
  "the %s group folds and unfolds by its heading, and the fold is kept as a shut group in issue.property-groups",
  async (group) => {
    const user = userEvent.setup();
    const { restore } = stubIssueApi();
    const { unmount } = renderDetails(undefined, OPEN_DRAWER);

    try {
      const fold = await waitFor(() => groupFold(group));
      const rows = () =>
        document.getElementById(`issue-property-group-${group}`)?.querySelector("dl");
      expect(fold, "the group is not open on arrival").toHaveAttribute("aria-expanded", "true");
      expect(rows(), "the group draws no rows").toBeVisible();

      await user.click(fold);
      expect(fold, "the heading did not fold its group").toHaveAttribute("aria-expanded", "false");
      expect(rows(), "the folded group still shows its rows").not.toBeVisible();
      expect(
        window.localStorage.getItem(FOLDS)?.split(","),
        "the fold was not kept as a shut group"
      ).toEqual([group]);

      await user.click(fold);
      expect(fold, "the heading did not unfold its group").toHaveAttribute("aria-expanded", "true");
      expect(rows(), "the unfolded group does not show its rows").toBeVisible();
      expect(window.localStorage.getItem(FOLDS), "the unfold left the group kept as shut").toBe("");
    } finally {
      unmount();
      restore();
      window.localStorage.removeItem(FOLDS);
    }
  }
);

test("a kept choice under the old issue.margin-sections folds no group", async () => {
  const { restore } = stubIssueApi();
  const old = FOLDS.replace("issue.property-groups", "issue.margin-sections");
  window.localStorage.setItem(old, "development,references,people,labels,where,review,code,about");
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await waitFor(() => groupFold("about"));
    for (const group of PROPERTY_GROUPS) {
      expect(groupFold(group), `the old choice folded ${group}`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
    }
  } finally {
    unmount();
    restore();
    window.localStorage.removeItem(old);
  }
});

function ReachRow({ row }: { row: DetailsRow }): ReactNode {
  const openDetailsAt = useOpenDetailsAt();
  return (
    <button onClick={() => openDetailsAt(row)} type="button">
      Reach the {row} row
    </button>
  );
}

const ROW_REQUESTS: readonly (readonly [DetailsRow, PropertyGroupName])[] = [
  ["labels", "labels"],
  ["due-date", "where"],
  ["repository", "code"],
  ["route", "people"],
];

test.each(ROW_REQUESTS)(
  "a reach for the %s row in its folded group unfolds the group first, then gives the row the focus",
  async (row, group) => {
    const user = userEvent.setup();
    const { restore } = stubIssueApi();
    const listProjects = spyOn(api, "listProjects").mockImplementation(
      () => new Promise(() => undefined)
    );
    window.localStorage.setItem(FOLDS, group);
    const view = render(
      <MemoryRouter initialEntries={["/issues/CORE-1"]}>
        <QueryClientProvider client={detailsQueryClient()}>
          <MarginProvider>
            <MarginSlotProvider drawer={OPEN_DRAWER} drawsSlot>
              <FollowingReaderActsProvider>
                <IssueWritesProvider issue={issue}>
                  <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
                </IssueWritesProvider>
              </FollowingReaderActsProvider>
              <ReachRow row={row} />
              <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
                <MarginBody />
              </aside>
            </MarginSlotProvider>
          </MarginProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const unfoldedAtFocus: boolean[] = [];
    const watch = (event: FocusEvent) => {
      if (
        event.target instanceof Element &&
        event.target.closest(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`)
      ) {
        unfoldedAtFocus.push(groupFold(group).getAttribute("aria-expanded") === "true");
      }
    };
    document.addEventListener("focusin", watch, true);

    try {
      const fold = await waitFor(() => groupFold(group));
      await waitFor(() => expect(fold).toHaveAttribute("aria-expanded", "false"));
      const reach = screen.getByRole("button", { name: `Reach the ${row} row` });

      await user.click(reach);
      await waitFor(() =>
        expect(rowAt(row).contains(document.activeElement), "the reach gave the row no focus").toBe(
          true
        )
      );
      expect(fold, "the reach left the row's group folded").toHaveAttribute(
        "aria-expanded",
        "true"
      );
      expect(unfoldedAtFocus[0], "the row took the focus while its group was still folded").toBe(
        true
      );
      expect(window.localStorage.getItem(FOLDS), "the unfold was not kept").toBe("");

      await user.click(reach);
      await waitFor(() => expect(rowAt(row).contains(document.activeElement)).toBe(true));
      expect(fold, "a second reach folded the open group").toHaveAttribute("aria-expanded", "true");
    } finally {
      document.removeEventListener("focusin", watch, true);
      view.unmount();
      listProjects.mockRestore();
      restore();
      window.localStorage.removeItem(FOLDS);
    }
  }
);

function IssueKeys(): null {
  useKeymapScope("issue");
  return null;
}

function renderWithKeys(details: IssueDetails, drawer?: MarginDrawer) {
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <IssueKeys />
          <MarginProvider>
            <MarginSlotProvider drawer={drawer} drawsSlot>
              <FollowingReaderActsProvider>
                <IssueWritesProvider issue={details}>
                  <DetailsSlot issue={details} route={{ key: "CORE-1", kind: "issue" }} />
                </IssueWritesProvider>
              </FollowingReaderActsProvider>
              <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
                <MarginBody />
              </aside>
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

test("on an issue with no label, the key l reaches the labels control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const view = renderWithKeys(issue);

  try {
    const control = within(await waitFor(() => rowAt("labels"))).getByRole("button", {
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    expect(control).toHaveAttribute("aria-expanded", "false");

    await user.keyboard("l");
    await waitFor(() =>
      expect(control, "l did not open the labels control").toHaveAttribute("aria-expanded", "true")
    );
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
    restore();
  }
});

// If this test fails because it is brittle, delete it.
test("while the labels are saving, the key l is off, and on again once the save lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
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
    getProjectLabels.mockRestore();
    restore();
  }
});

// If this test fails because it is brittle, delete it.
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
                <IssueWritesProvider issue={issue}>
                  <DetailsSlot issue={issue} route={{ key: "CORE-1", kind: "issue" }} />
                </IssueWritesProvider>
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

test("with Labels folded, l unfolds Labels first and then opens the labels control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const getProjectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const view = renderWithKeys(issue, OPEN_DRAWER);

  try {
    const row = await waitFor(() => rowAt("labels"));
    const fold = groupFold("labels");
    await user.click(fold);
    expect(fold, "the Labels heading did not fold Labels").toHaveAttribute(
      "aria-expanded",
      "false"
    );
    const control = within(row).getByRole("button", {
      hidden: true,
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    const unfoldedFirst: boolean[] = [];
    const watch = () => {
      unfoldedFirst.push(fold.getAttribute("aria-expanded") === "true");
    };
    document.addEventListener("focusin", watch, true);
    try {
      await user.keyboard("l");
      await waitFor(() =>
        expect(control, "l did not open the labels control").toHaveAttribute(
          "aria-expanded",
          "true"
        )
      );
    } finally {
      document.removeEventListener("focusin", watch, true);
    }
    expect(fold, "l left Labels folded").toHaveAttribute("aria-expanded", "true");
    expect(unfoldedFirst[0], "l moved the focus before Labels unfolded").toBe(true);
  } finally {
    view.unmount();
    getProjectLabels.mockRestore();
    restore();
    window.localStorage.removeItem(FOLDS);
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
    const link = await screen.findByRole("link", { name: issueLinkName("CORE-2") });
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
    await waitFor(() => detailsRow(PROPERTY_LABELS.parent));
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
    await screen.findByRole("link", { name: issueLinkName("CORE-9") });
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
    expect(screen.queryByRole("link", { name: issueLinkName("CORE-9") })).not.toBeInTheDocument();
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
    await waitFor(() => detailsRow(PROPERTY_LABELS.parent));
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

test.each(lateEndings)(
  "a parent save %s says it can be saved anew while the issue is open, and that it is closed once it is",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const { getIssue, patchIssue, restore } = stubIssueApi();
    patchIssue.mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
    );
    const { queryClient, unmount } = renderDetails();

    try {
      await waitFor(() => detailsRow(PROPERTY_LABELS.parent));
      await user.click(
        within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
          name: CONTROL_LABELS.set_parent,
        })
      );
      await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
      await user.paste("CORE-9");
      jest.useFakeTimers();
      await userOnFakeClock().click(
        screen.getByRole("button", { name: CONTROL_LABELS.save_parent })
      );
      await end(queryClient, patchIssue);
      const line = () =>
        detailsRow(PROPERTY_LABELS.parent).querySelector(`#${PARENT_ERROR_ID}`)?.textContent;
      expect(line()).toBe(
        stoppedWriteNote("the new parent", "saved", {
          anew: "Saving it again sends it as a new write.",
          stopped,
        })
      );

      drawIssue(getIssue, queryClient, closedIssue);
      expect(
        line(),
        "the stopped save's line on a closed issue offers a save the row does not draw"
      ).toBe(
        stoppedWriteNote("the new parent", "saved", {
          anew: "The issue is closed, so the parent cannot be saved again.",
          stopped,
        })
      );
    } finally {
      realClock();
      unmount();
      restore();
    }
  }
);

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

test.each(lateEndings)(
  "a route save %s says in its row that it may have been saved, not that it failed, and that the issue is closed once it is",
  async (_ending, { end, stopped }) => {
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
      await userOnFakeClock().click(
        screen.getByRole("button", { name: CONTROL_LABELS.save_route })
      );
      await end(queryClient, patchIssue);
      expect(within(rowAt("route")).getByRole("alert").textContent).toBe(
        stoppedWriteNote("this change to the issue", "saved", {
          anew: "Retry sends what the field holds now as a new write.",
          stopped,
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
          stopped,
        })
      );
      expect(
        within(rowAt("route")).queryByRole("button", { name: CONTROL_LABELS.retry })
      ).toBeNull();
    } finally {
      realClock();
      unmount();
      restore();
    }
  }
);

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
    expect(retry, "Retry does not say why it takes no press").toHaveAccessibleDescription(
      ANSWER_LINES.saving_field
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
  const control = (row: DetailsRow) =>
    row === "parent"
      ? within(rowAt(row)).getByRole("button", {
          name: new RegExp(`^(${CONTROL_LABELS.set_parent}|${CONTROL_LABELS.edit_parent})$`, "u"),
        })
      : routeControl();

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

    await within(rowAt("parent")).findByRole("link", { name: issueLinkName("CORE-9") });
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.edit_parent }));
    await user.click(within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(document.activeElement, "Cancel of the parent's editor left the focus on the page").toBe(
      control("parent")
    );
    expect(control("parent")).toHaveAccessibleName(CONTROL_LABELS.edit_parent);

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

test("on a closed issue, leaving the parent's editor hands the focus to Where it sits' heading, and the route's to People's", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.set_parent }));
    await screen.findByLabelText(PROPERTY_LABELS.parent);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      document.activeElement,
      "Cancel of the parent's editor on a closed issue did not give the focus to Where it sits' heading"
    ).toBe(groupFold("where"));

    drawIssue(getIssue, queryClient, issue);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await screen.findByLabelText(PROPERTY_LABELS.route);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(within(rowAt("route")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(
      document.activeElement,
      "Cancel of the route's editor on a closed issue did not give the focus to People's heading"
    ).toBe(groupFold("people"));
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
    const link = await screen.findByRole("link", { name: issueLinkName("CORE-2") });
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

test("a close made elsewhere leaves the focus on the route's control, which then refuses a press and says why", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    const control = await screen.findByRole("button", { name: "Messages default to no route" });
    act(() => control.focus());
    drawIssue(getIssue, queryClient, closedIssue);
    await waitFor(() =>
      expect(control, "the close left the route's control taking presses").toHaveAttribute(
        "aria-disabled",
        "true"
      )
    );
    expect(control, "the route's control does not say why it refuses").toHaveAccessibleDescription(
      STATE_LINES.closed
    );
    await settleFocus();
    expect(control.tabIndex, "the close left the route's control in the Tab order").toBe(-1);
    expect(document.activeElement, "the close moved the focus off the route's control").toBe(
      control
    );
    await user.keyboard("{Enter}");
    await user.click(control);
    expect(
      screen.queryByLabelText(PROPERTY_LABELS.route),
      "a press on a closed issue's route opened its editor"
    ).toBeNull();
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

async function tabStops(user: ReturnType<typeof userEvent.setup>): Promise<Element[]> {
  act(() => (document.activeElement as HTMLElement | null)?.blur());
  const stops: Element[] = [];
  for (;;) {
    await user.tab();
    const { activeElement } = document;
    if (activeElement === null || activeElement === document.body) return stops;
    if (stops.includes(activeElement)) return stops;
    stops.push(activeElement);
  }
}

test.each([
  ["parent", CONTROL_LABELS.set_parent],
  ["route", "Messages default to no route"],
] as const)(
  "on a closed issue Tab passes the route's control and the %s editor's box, and stops on Save and Cancel",
  async (field, opener) => {
    const user = userEvent.setup();
    const { getIssue, restore } = stubIssueApi();
    const { queryClient, unmount } = renderDetails();
    const routeControl = () => screen.getByRole("button", { name: "Messages default to no route" });

    try {
      await screen.findByRole("button", { name: opener });
      expect(await tabStops(user), "Tab never stops on an open issue's route").toContain(
        routeControl()
      );
      await user.click(screen.getByRole("button", { name: opener }));
      const box = await screen.findByLabelText(PROPERTY_LABELS[field]);
      expect(await tabStops(user), `Tab never stops on an open issue's ${field} box`).toContain(
        box
      );

      drawIssue(getIssue, queryClient, closedIssue);
      await waitFor(() => expect(box).toHaveAttribute("aria-disabled", "true"));
      const stops = await tabStops(user);
      expect(stops, `Tab stops on a closed issue's ${field} box`).not.toContain(box);
      const row = within(rowAt(field));
      expect(stops).toContain(row.getByRole("button", { name: CONTROL_LABELS[`save_${field}`] }));
      const cancel = row.getByRole("button", { name: CONTROL_LABELS.cancel });
      expect(stops).toContain(cancel);

      await user.click(cancel);
      expect(await tabStops(user), "Tab stops on a closed issue's route").not.toContain(
        routeControl()
      );
    } finally {
      unmount();
      restore();
    }
  }
);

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
        "the close left the route's control taking presses"
      ).toHaveAttribute("aria-disabled", "true")
    );
    expect(document.activeElement, "the close moved the focus off the busy Save").toBe(save);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("a close made elsewhere refuses the open blocked-by editor's Save and holds its box, and both say why", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    const box = await screen.findByLabelText("Issues CORE-1 waits on");
    await user.click(box);
    await user.paste("CORE-3");
    drawIssue(getIssue, queryClient, closedIssue);
    const save = screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by });
    await waitFor(() =>
      expect(save, "the close left Save taking presses").toHaveAttribute("aria-disabled", "true")
    );
    expect(save, "a closed issue's Save says it is busy").not.toHaveAttribute("aria-busy");
    expect(save).toHaveAccessibleDescription(STATE_LINES.closed);
    expect(box).toHaveAccessibleDescription(`${HELP_LINES.blocked_by} ${STATE_LINES.closed}`);
    await settleFocus();
    expect(document.activeElement, "the close moved the caret out of the box").toBe(box);
    expect(box.tabIndex, "the close took the box out of the Tab order").toBe(0);
    await user.keyboard("9{Enter}");
    await user.click(save);
    expect(box, "a closed issue's box takes typing").toHaveValue("CORE-3");
    expect(patchIssue, "a closed issue's Save sent the list").not.toHaveBeenCalled();
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(screen.queryByLabelText("Issues CORE-1 waits on")).toBeNull();
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

test("while a route is being saved the parent editor's Save waits for it and does not say it is busy", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saved = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saved.promise);
  const { unmount } = renderDetails();

  try {
    const routeName = "Messages default to no route";
    await user.click(await screen.findByRole("button", { name: routeName }));
    await user.type(screen.getByLabelText(PROPERTY_LABELS.route), "role:reviewer");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));

    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.set_parent }));
    await user.type(screen.getByLabelText(PROPERTY_LABELS.parent), "CORE-2");
    const save = screen.getByRole("button", { name: CONTROL_LABELS.save_parent });
    expect(save, "the parent's Save says it is busy with the route").not.toHaveAttribute(
      "aria-busy"
    );
    expect(save).toHaveAttribute("aria-disabled", "true");
    expect(save).toHaveAccessibleDescription(STATE_LINES.other_change_saving);
    await user.click(save);
    expect(patchIssue).toHaveBeenCalledTimes(1);

    await user.click(screen.getByRole("button", { name: "Messages default to role:reviewer" }));
    expect(
      screen.getByRole("button", { name: CONTROL_LABELS.save_route }),
      "the route's own Save does not say it is busy"
    ).toHaveAttribute("aria-busy", "true");

    await act(async () => saved.resolve({ ...issue, route: "role:reviewer" }));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.set_parent }));
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenLastCalledWith("CORE-1", { parent: "CORE-2" }, keyedAttempt)
    );
  } finally {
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

test("with a pin, a window focus past 30 s reads none of Pinned's questions and comments again", async () => {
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
      expect(client.isFetching()).toBe(0);
    });
    await focusPastStaleness(client);
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    expect(pinnedAsks(), "a window focus read Pinned's questions again").toHaveLength(1);
    expect(pinReads.comments, "a window focus read Pinned's comments again").toHaveBeenCalledTimes(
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
    pinnedState(conversationItemId("comment", comment), `message:${message}`)
  );
  pinReads.comments.mockResolvedValue([
    {
      ...commentOf(comment, "Ship the fix tonight. Then watch the board."),
      edited_at: PIN_EDITED_AT,
    },
    movedMessage(
      messageOf(message, "Hold the deploy. Until Friday.", { edited_at: PIN_EDITED_AT })
    ),
  ]);
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const mark = ` · ${CONTROL_LABELS.post_edited}`;
    for (const [kind, id, line] of [
      ["comment", comment, "Ship the fix tonight."],
      ["message", message, "Hold the deploy."],
    ] as const) {
      const pin = conversationItemId("comment", id);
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
    pinnedState(conversationItemId("comment", comment), `message:${message}`)
  );
  pinReads.comments.mockResolvedValue([
    { ...commentOf(comment, "Ship the fix tonight."), ...deletion },
    movedMessage(messageOf(message, "Hold the deploy.", deletion)),
  ]);
  const { unmount } = renderDetails();

  try {
    await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    const opening = `${CONTROL_LABELS.post_deleted_by} ${CONTROL_LABELS.unnamed_author} · `;
    for (const [kind, id, words] of [
      ["comment", comment, "Ship the fix tonight."],
      ["message", message, "Hold the deploy."],
    ] as const) {
      const pin = conversationItemId("comment", id);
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
        buildIssuePath({ id, key: "CORE-1", kind: "comment" })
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

function drawnRow(name: string): Promise<HTMLElement> {
  return waitFor(() => detailsRow(name));
}

async function firstPinLink(): Promise<HTMLElement> {
  const section = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
  return within(section).findByRole("link", { name: PIN_WORDS[FIRST_PIN] });
}

async function openFiles(user: UserEvent, count: number): Promise<HTMLElement> {
  await user.click(
    await screen.findByRole("button", { name: `${PROPERTY_LABELS.files} ${count}` })
  );
  return screen.findByTestId("issue-files");
}

function routeControl(): HTMLElement {
  return within(rowAt("route")).getByRole("button", { name: /^Messages default to / });
}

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
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByRole("link", {
          name: issueLinkName("CORE-5"),
        }),
    },
  ],
  [
    "Blocks' Show more, the issues that wait falling to 10",
    {
      after: { waiting: keysFrom2(GROUP_PAGE) },
      before: { waiting: keysFrom2(GROUP_PAGE + 1) },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByRole("button", { name: SHOW_MORE }),
    },
  ],
  [
    "Blocked by's link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: ["CORE-3"], needs: ["CORE-3"] } },
      before: {
        issue: { ...issue, blocked_by: ["CORE-2", "CORE-3"], needs: ["CORE-2", "CORE-3"] },
      },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocked_by)).findByRole("link", {
          name: issueLinkName("CORE-2"),
        }),
    },
  ],
  [
    "Blocked by's last link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: [], needs: [] } },
      before: { issue: { ...issue, blocked_by: ["CORE-2"], needs: ["CORE-2"] } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocked_by)).findByRole("link", {
          name: issueLinkName("CORE-2"),
        }),
    },
  ],
  [
    "the parent's link, the parent cleared in another session",
    {
      after: { issue: { ...issue, parent: null } },
      before: { issue: { ...issue, parent: "CORE-2" } },
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.parent)).findByRole("link", {
          name: issueLinkName("CORE-2"),
        }),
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
      focused: async (user) =>
        within(await openFiles(user, 3)).findByRole("link", { name: /^notes-02\.md/ }),
    },
  ],
  [
    "Files' Show more, the files falling to 10",
    {
      after: { issue: withNotes(GROUP_PAGE - 1) },
      before: { issue: withNotes(GROUP_PAGE) },
      focused: async (user) =>
        within(await openFiles(user, GROUP_PAGE + 1)).findByRole("button", { name: SHOW_MORE }),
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
    "Advances' add control, disabled by the issue closed in another session",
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
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
    pinReads.comments.mockResolvedValue(
      Object.entries(PIN_WORDS).map(([id, words]) => commentOf(id, words))
    );
    const hold = (held: Held, queryClient?: QueryClient) => {
      const details = { ...(held.issue ?? issue), blocks: [...(held.waiting ?? [])] };
      const state = pinnedState(
        ...(held.pins ?? []).map((id) => conversationItemId("comment", id))
      );
      getIssue.mockResolvedValue(details);
      getMyState.mockResolvedValue(state);
      if (queryClient === undefined) return;
      act(() => {
        queryClient.setQueryData(issueQuery("CORE-1").queryKey, details);
        queryClient.setQueryData(userStateQuery().queryKey, state);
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
        screen.getByTestId("issue-property-groups").contains(document.activeElement),
        "an element of Details took the focus"
      ).toBe(false);
    } finally {
      stopBlurring();
      unmount();
      priorities.mockRestore();
      restore();
    }
  }
);

test("each file in Details has the sign and the word of its kind, and the sign is hidden from a screen reader", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const noted = withNotes(2);
  const artifacts = (noted.artifacts ?? []).map((artifact, index) => ({
    ...artifact,
    kind: ["doc", "image", "file"][index] ?? artifact.kind,
  }));
  getIssue.mockResolvedValue({ ...noted, artifacts });
  const { unmount } = renderDetails();
  try {
    await user.click(
      await screen.findByRole("button", { name: `${PROPERTY_LABELS.files} ${artifacts.length}` })
    );
    const files = within(await screen.findByTestId("issue-files")).getAllByRole("link");
    expect(
      files.map((file) => {
        const sign = file.querySelector("svg");
        return {
          hidden: sign?.getAttribute("aria-hidden"),
          sign: sign?.getAttribute("data-sign"),
          word: file.lastElementChild?.firstChild?.textContent,
        };
      })
    ).toEqual([
      { hidden: "true", sign: "document", word: FILE_WORDS.document },
      { hidden: "true", sign: "image", word: FILE_WORDS.image },
      { hidden: "true", sign: "file", word: FILE_WORDS.file },
    ]);
  } finally {
    unmount();
    restore();
  }
});

test("a stale approval of the primary document draws Approve of its latest version and Request changes, before and after a request for it waits on the reader", async () => {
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
  const { queryClient, unmount } = renderDetails(undefined, OPEN_DRAWER);
  const actions = () =>
    within(screen.getByTestId("issue-details-approval-steps"))
      .queryAllByRole("button", { name: /^(Approve|Request changes)\b/ })
      .map((button) => button.textContent?.trim());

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
    expect(
      actions(),
      "Details draws no Approve of the latest version or no Request changes on the primary document's stale approval"
    ).toEqual(["Approve v3", "Request changes"]);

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
    await waitFor(() => expect(pinReads.asks).toHaveBeenLastCalledWith("CORE-1", "open"));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(
      actions(),
      "a request for the stale approval waiting on the reader took an approval control away"
    ).toEqual(["Approve v3", "Request changes"]);
  } finally {
    unmount();
    restore();
  }
});

test("on an issue with no gate, Review names the spec step and links the version that waits for approval, as main's Details does", async () => {
  const { getIssue, restore } = stubIssueApi();
  const approval = {
    at: "2026-09-10T00:00:00Z",
    by: { id: "alice", kind: "user" as const },
    carries_version: null,
    latest_version: 2,
    state: "awaiting",
    version: 2,
  };
  getIssue.mockResolvedValue({
    ...issue,
    approval_gate: [],
    artifacts: [{ ...specArtifact, approval }],
  } satisfies IssueDetails);
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const steps = await screen.findByTestId("issue-details-approval-steps");
    const spec = steps.querySelector<HTMLElement>('[data-approval-step="spec"]');
    expect(spec, "Review draws no spec step for the primary document").not.toBeNull();
    if (spec === null) return;
    expect(within(spec).getByText("Spec"), "Review does not name the spec step").not.toBeNull();
    expect(
      spec.querySelector(`[data-approval-artifact="${specArtifact.id}"]`),
      "the spec step draws no approval of the primary document"
    ).not.toBeNull();
    const version = within(spec).getByRole("link", { name: "spec.md, version 2" });
    expect(version.getAttribute("href")).toBe(
      buildIssuePath({ key: "CORE-1", kind: "artifact", slug: specArtifact.slug, version: 2 })
    );
    expect(
      within(spec)
        .getAllByRole("button", { name: /^(Approve|Request changes)$/ })
        .map((button) => button.textContent?.trim()),
      "Review's one approval does not keep Approve and Request changes under their own names"
    ).toEqual(["Approve", "Request changes"]);
  } finally {
    unmount();
    restore();
  }
});

function gatedReview(relations: Pick<IssueDetails, "blocked_by" | "blocks" | "needs" | "parent">) {
  const approval = {
    at: "2026-09-10T00:00:00Z",
    by: { id: "alice", kind: "user" as const },
    carries_version: null,
    latest_version: 3,
    state: "stale",
    version: 2,
  };
  return {
    ...issue,
    ...relations,
    approval_gate: [
      { approval: null, artifact_id: null, step: "criteria" },
      { approval, artifact_id: specArtifact.id, step: "spec" },
    ],
    artifacts: [{ ...specArtifact, approval }],
  } satisfies IssueDetails;
}

test("with no parent, no blocker and no blocked issue, Review draws its approval at once and reads no titles", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue(gatedReview({ blocked_by: [], blocks: [], needs: [], parent: null }));
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(
    () => new Promise(() => undefined)
  );
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const steps = await screen.findByTestId(
      "issue-details-approval-steps",
      {},
      { timeout: RELATION_TITLES_WAIT_MS / 3 }
    );
    expect(
      within(steps).getAllByRole("button", { name: /^(Approve|Request changes)\b/ }).length,
      "Review draws no Approve or Request changes"
    ).toBe(2);
    expect(
      titles,
      "Review waited on a read of titles the issue has none of"
    ).not.toHaveBeenCalled();
  } finally {
    titles.mockRestore();
    unmount();
    restore();
  }
});

function approvalHeld(): { held: boolean; reachable: number } {
  const steps = screen.queryByTestId("issue-details-approval-steps");
  const group = document.getElementById("issue-property-group-review");
  const line = group === null ? null : within(group).queryByText(ANSWER_LINES.loading_review);
  return {
    held: steps === null && line?.getAttribute("role") === "status",
    reachable: screen.queryAllByRole("button", { name: /^(Approve|Request changes)\b/ }).length,
  };
}

test("while the titles of a blocker are out, Review draws its heading and no approval, and a read that hangs keeps Approve away no longer than the short wait", async () => {
  jest.useFakeTimers();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue(
    gatedReview({ blocked_by: ["CORE-3"], blocks: [], needs: ["CORE-3"], parent: null })
  );
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(
    () => new Promise(() => undefined)
  );
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await tick(500, 50);
    expect(titles, "Where it sits asked for no titles").toHaveBeenCalled();
    expect(
      groupFold("review"),
      "Review's heading does not stand while the titles are out"
    ).toBeTruthy();
    expect(approvalHeld(), "Review showed its approval before the titles above it landed").toEqual({
      held: true,
      reachable: 0,
    });

    await tick(RELATION_TITLES_WAIT_MS - 1_000, 50);
    expect(approvalHeld(), "Review showed its approval before the short wait ended").toEqual({
      held: true,
      reachable: 0,
    });

    await tick(1_000, 50);
    expect(
      approvalHeld(),
      "a title read that hangs kept Approve and Request changes away past the short wait"
    ).toEqual({ held: false, reachable: 2 });
  } finally {
    realClock();
    titles.mockRestore();
    unmount();
    restore();
  }
});

test("Review's Approval row is a row of its group's list, as every other group's rows are", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    await screen.findByTestId("issue-review");
    const group = document.getElementById("issue-property-group-review");
    expect(
      [...(group?.querySelectorAll(":scope > dl > div > dt") ?? [])].map(
        (term) => term.textContent
      ),
      "Review's Approval row is not a row of its group's list"
    ).toEqual([PROPERTY_LABELS.approval]);
  } finally {
    unmount();
    restore();
  }
});

test("Review says why the primary document was sent back, after its chip", async () => {
  const { getIssue, restore } = stubIssueApi();
  const approval = {
    at: "2026-09-10T00:00:00Z",
    by: { id: "bob", kind: "user" as const },
    carries_version: null,
    latest_version: 1,
    reason: "Name the limits.",
    state: "changes_requested",
    version: 1,
  };
  const sentBack: IssueDetails = { ...issue, artifacts: [{ ...specArtifact, approval }] };
  getIssue.mockResolvedValue(sentBack);
  const { unmount } = renderDetails(undefined, OPEN_DRAWER);

  try {
    const review = await screen.findByTestId("issue-review");
    expect(await within(review).findByText("Changes requested")).not.toBeNull();
    await waitFor(() =>
      expect(
        review.querySelector('[data-approval-step-reason="spec"]')?.textContent,
        "Review draws no reason for the primary document's change request"
      ).toBe("Spec: bob requested changes on v1 · Name the limits.")
    );
  } finally {
    unmount();
    restore();
  }
});
