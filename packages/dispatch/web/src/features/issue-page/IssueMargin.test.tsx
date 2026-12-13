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
import { MemoryRouter, useLocation } from "react-router-dom";

import { commentDeliveryFields } from "../../__tests__/comment-fixture";
import { displayTree } from "../../__tests__/display-trees";
import { realClock } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { sidebarRow } from "../../__tests__/issue-details";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { messageCorrectionFields } from "../../__tests__/message-fixture";
import { installResizeObserver } from "../../__tests__/scroll-box";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { primarySpec } from "../../api/issue-cache";
import { issueQuery, userStateQuery } from "../../api/queries";
import { isLiveQuery } from "../../api/query-refresh";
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
  UserState,
} from "../../api/types";
import {
  pageFailedText,
  pageHeaderControl,
  textSecondaryHoverToPrimary,
} from "../../theme/classes";
import { linkText } from "../../theme/shell-classes";
import { dueDateControlName, dueDateTextControlName } from "../issue/DueDateControl";
import { componentsControlName } from "../issue/IssueComponentsLine";
import { labelsControlName } from "../issue/IssueLabels";
import { IssueReferencedBy } from "../issue/IssueReferencedBy";
import {
  ISSUE_SIDEBAR_ATTRIBUTE,
  ISSUE_SIDEBAR_SELECTOR,
  SidebarFold,
  SidebarGroup,
} from "../issue/IssueSidebar";
import { IssueSidebarGroups, PARENT_ERROR_ID } from "../issue/IssueSidebarGroups";
import { conversationItemId, eventItemId, pinnedItemMarker, stateForIssue } from "../issue/pins";
import { repoControlName, repoTextControlName } from "../issue/RepoControl";
import { blockedByRefusal, useSidebarBlockedBy } from "../issue/useIssueBlockedBy";
import { type DocumentBridge, MarginProvider, useMargin } from "../margin/margin-context";
import { issue as marginIssue, specArtifact } from "../margin/margin-fixture";
import { addPriorityControlName, priorityTriggerName } from "../priorities/IssuePriorityLine";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { buildIssuePath, parseIssuePath } from "../refs/page-routes";
import { ReferencedBy } from "../refs/ReferencedBy";
import { ReferenceNamesProvider } from "../refs/reference-names";
import { buildDispatchReference } from "../refs/routes";
import { KeymapProvider } from "../shell/KeymapProvider";
import { appKeymap, useKeymapScope } from "../shell/keymap";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { DetailsHistory } from "./details-more";
import { blockedByControlName, referencedByControlName } from "./details-names";
import { emptyDetailsReads } from "./details-reads-fixture";
import { IssuePins } from "./IssuePins";
import { narrowIssue, patchAnswer, sessionClaim, settleFocus } from "./issue-fixtures";
import {
  FilledMarginSlot,
  type MarginDrawer,
  MarginSlotProvider,
  useMarginDrawerState,
  useMarginSlotFill,
} from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { PROPERTY_LABELS } from "./page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  DUE_DATE_REFUSALS,
  NODE_TYPE_NAMES,
  STATE_LINES,
} from "./page-words";
import { Publisher, publishedNames } from "./projection-fixture";
import { FollowingReaderActsProvider } from "./reader-acts";
import { architecture, offPageColours } from "./shared-controls-fixture";
import { PAGE_SIZE, SHOW_MORE, showMoreName } from "./show-more-fixture";
import { SidebarSlot } from "./slots/sidebar";
import { AppProviders, renderAtBrowserEntry } from "./slots/stage-fixtures";
import { firstUsableControlIn, firstUsableIn } from "./usable-control";
import { useIssueHeaderWrites } from "./useIssueHeaderWrites";
import { appClient, focusPastStaleness, restoreWindowFocus } from "./window-focus-fixture";

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

/** The fixture's issue, closed. */
const closedIssue: IssueDetails = { ...issue, closed_at: "2026-09-10T00:00:00Z", status: "done" };

/** The fixture's issue with its spec and `count` notes, named in order. */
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

/** What references CORE-1, the answer of Referenced by's list: nothing. */
const NOTHING_REFERENCES: GraphReferences = {
  edges: [],
  node: graphNode({
    id: "CORE-1",
    issue_key: "CORE-1",
    kind: "issue",
    ref: buildDispatchReference({ key: "CORE-1", kind: "issue" }),
  }),
};

/** What references CORE-1 once another issue waits on it: one source, which the list links. */
const WAITER_REFERENCES: GraphReferences = {
  ...NOTHING_REFERENCES,
  edges: [waitingEdge("CORE-5", "Ship the release")],
};

/** The failure a read of Details meets in the cases below. */
function readFailure(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "read failed" });
}

/** The keys CORE-2, CORE-3 and on, `count` of them. */
function keysFrom2(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `CORE-${index + 2}`);
}

/** An open Details drawer, whose `setOpen` and `setPage` do nothing. */
const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

/** The page's words the labels control, the components picker and the Repository row's text
 *  control are named from inside `NoTooltips` (`labelsControlName`, `componentsControlName`,
 *  `repoTextControlName`). */
const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

/** The client every read of Details goes through by default (`renderDetails`): one whose answered
 *  reads are never stale, so none of those is read again by its age or a window focus; a read that
 *  holds no answer, as one whose first read failed does, is stale all the same. */
function detailsQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
}

/** Details as the details slot draws it (`slots/details.tsx`), alone and inside `NoTooltips`:
 *  the panel over its own set of the issue's writes, on the cached issue, so a write's landing
 *  is what the panel draws next. `beside` is drawn above it, over writes of its own. It is drawn
 *  under the names store, as the app draws the margin's slot (`app.tsx`), which nothing
 *  publishes to unless `beside` does. `drawer` is the Details drawer it is drawn in; with none,
 *  Details makes none of the reads it makes only while open. `redraw` draws the same Details in
 *  the drawer it is handed, as a drawer that opens or closes does. `queryClient` is the client
 *  every read goes through, by default a new `detailsQueryClient()`. `editsBlockedBy` draws the
 *  Blocked by row's editor, which the page's own sidebar holds (`useSidebarBlockedBy`). */
function renderDetails(
  beside?: (issue: IssueDetails) => ReactNode,
  drawer?: MarginDrawer,
  queryClient = detailsQueryClient(),
  editsBlockedBy = false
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
                        <Details editsBlockedBy={editsBlockedBy} issue={details} state={state} />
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

function Details({
  editsBlockedBy,
  issue,
  state,
}: {
  editsBlockedBy: boolean;
  issue: IssueDetails;
  state: UserState | undefined;
}) {
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  const [parentEditing, setParentEditing] = useState(false);
  const [routeEditing, setRouteEditing] = useState(false);
  const blockedBy = useSidebarBlockedBy(issue.key);
  return (
    // The box the page's slot draws the groups into, by the mark its other parts find it by
    // (`issue/IssueSidebar.tsx`'s `ISSUE_SIDEBAR_ATTRIBUTE`): `t o` and `t v` reach the
    // Collaborators row and the history inside it, and a row of the page tells a focus that
    // went to the sidebar from one that went to the page's body.
    <aside aria-label="Issue properties" {...{ [ISSUE_SIDEBAR_ATTRIBUTE]: "" }}>
      <IssueSidebarGroups
        after={
          <>
            <SidebarGroup title="Your pins">
              <IssuePins
                dismissed={
                  state === undefined
                    ? undefined
                    : (stateForIssue(state, issue.key).dismissed ?? [])
                }
                issueKey={issue.key}
              />
            </SidebarGroup>
            <SidebarGroup title="History">
              <DetailsHistory issue={issue} state={state} />
            </SidebarGroup>
          </>
        }
        blockedBy={editsBlockedBy ? blockedBy : undefined}
        claim={{
          release: () => writes.releaseClaim.mutate(issue.key),
          releasing: writes.releaseClaim.isPending,
        }}
        documentArtifact={primarySpec(issue)}
        drafts={writes.drafts}
        fieldSave={writes}
        isClosed={issue.closed_at !== null}
        issue={issue}
        labels={{
          save: (next) => writes.labels.mutateAsync({ issueKey: issue.key, labels: next }),
          saving: writes.labels.isPending,
        }}
        onParentEditing={setParentEditing}
        onRouteEditing={setRouteEditing}
        parentEditing={parentEditing}
        routeEditing={routeEditing}
        saving={writes.updateIssue.isPending}
      />
    </aside>
  );
}

/** The reads Details makes of the fixture's issue: the issue's own, answered with `issue`, and
 *  every other read as `emptyDetailsReads` answers it, the reader's state holding the issue
 *  unread and unpinned; and the issue's PATCH answered as the server does, with the narrow
 *  `Issue`. */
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

/** Draws `details` as the issue Dispatch holds now: the cached issue Details draws, and the
 *  answer to the issue's next read. */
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

/** One row of the sidebar, by the label it stands under (`sidebarRow`). */
function detailsRow(name: string): HTMLElement {
  return sidebarRow(document.body, name);
}

/** The box the sidebar's slot draws its groups into, mounted for the life of the page: the
 *  page's own `aside` (`IssueOutlinePage`), which a test stands in for. */
function sidebarPlace(): { box: HTMLElement; report: null } {
  const box = document.createElement("div");
  document.body.append(box);
  return { box, report: null };
}

/** Where a page control reaches each sidebar property: under its row or group label. */
const SIDEBAR_PLACE_OF = {
  collaborators: '[data-sidebar-row="Collaborators"]',
  labels: '[data-sidebar-group="Labels"]',
  parent: '[data-sidebar-row="Parent"]',
  route: '[data-sidebar-row="Messages go to"]',
} as const;
type SidebarPlace = keyof typeof SIDEBAR_PLACE_OF;

/** The Parent row's control while the issue has no parent. Its words are the row's value,
 *  "None", and its name starts with them, since a name that does not hold the visible text
 *  leaves the control out of a voice user's reach (`IssueParentDetails`, WCAG 2.5.3); the
 *  header's "⋯" entry says "Set parent issue" alone. */
const SET_PARENT_IN_ROW = "None, set parent issue";

/** The row of the sidebar a control elsewhere on the page opens it at. */
function rowAt(row: SidebarPlace): HTMLElement {
  const found = document.querySelector(SIDEBAR_PLACE_OF[row]);
  if (!(found instanceof HTMLElement)) throw new Error(`the sidebar draws no ${row} row`);
  return found;
}

/** The edge by which the issue `key` waits on CORE-1, as the Blocks row's read answers it
 *  (`getReferences` of kind `blocked_by`): `excerpt` is the title the edge carries. */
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

/** Records each Escape before the editor handles it, so its final `defaultPrevented` value can
 *  be checked even when the editor stops propagation. `taken` records only presses that reach
 *  the window's bubble listener, where the page's keys and phone sheets would hear them. */
function watchEscapes(): {
  readonly pressed: KeyboardEvent[];
  readonly stop: () => void;
  readonly taken: boolean[];
} {
  const pressed: KeyboardEvent[] = [];
  const taken: boolean[] = [];
  const capture = (event: KeyboardEvent) => {
    if (event.key === "Escape") pressed.push(event);
  };
  const record = (event: KeyboardEvent) => {
    if (event.key === "Escape") taken.push(event.defaultPrevented);
  };
  window.addEventListener("keydown", capture, true);
  window.addEventListener("keydown", record);
  return {
    pressed,
    stop: () => {
      window.removeEventListener("keydown", capture, true);
      window.removeEventListener("keydown", record);
    },
    taken,
  };
}

/** Opens an editor of a row by the row's control named `control`, then presses Escape on the
 *  editor's Save (named `save`) and, the editor opened again, on its Cancel. Each press is the
 *  editor's, as Escape in its box is: the editor (its box named `box`) is closed, the row's
 *  control holds the focus again, and the press reached the window, where the page's own Escape
 *  that closes Details and the phone's Details sheet listens (`shell/keymap.ts`, `useDialog.ts`),
 *  only marked taken, which that Escape passes over, or not at all, where the editor stopped it. */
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
      const before = escapes.pressed.length;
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
        escapes.pressed.slice(before).map((event) => event.defaultPrevented),
        `Escape on the editor's ${button} was not marked taken`
      ).toEqual([true]);
    }
  } finally {
    escapes.stop();
  }
}

// Escape in an editor's box closed that editor alone, but no control took an Escape on its Save
// or its Cancel, so the page's own Escape closed the whole of Details - the phone's Details sheet
// with it - and the focus fell to the page's body. Escape anywhere in an editor is the editor's.
test("Escape on the parent's Save or Cancel closes its editor alone, with the focus back on Set parent issue", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await expectEscapeLeavesEditor(user, {
      box: PROPERTY_LABELS.parent,
      control: SET_PARENT_IN_ROW,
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

/** Details with the Blocked by row's editor, as the page's sidebar draws it. */
function renderBlockedByEditor() {
  return renderDetails(undefined, undefined, detailsQueryClient(), true);
}

/** The link of the issue `key` in the Blocked by row, once the row draws it. */
function blockerLink(key: string): HTMLElement | null {
  return detailsRow(PROPERTY_LABELS.blocked_by).querySelector(`[data-sidebar-issue="${key}"]`);
}

test("the blocked-by editor stays open on a refusal and says what Dispatch refused", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    )
  );
  const { unmount } = renderBlockedByEditor();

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
    // The key is the reader's own text inside the page's sentence (c-plain-words).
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

// A blocked-by save the reader stopped may have been saved: the editor says so, in the page's
// words and not as Dispatch's, and stays open with the list in it, rather than say the save
// failed. Its Save is a press of its own, so the sentence says Save sends what the box holds then
// as a new write, and Save does: under a key of its own, not the stopped save's.
test("a blocked-by save the reader stopped says it may have been saved, and Save sends it anew", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderBlockedByEditor();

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
    // The new save lands, which closes the editor.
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

// A blocked-by save that ends without Dispatch's answer - an error of the page's own, which ends
// the write at once (`writeUnderKey`) - says the page's own line, marked as the page's words and
// not as Dispatch's. A refusal the page has no sentence for is what Dispatch said, marked so.
test("a blocked-by save that fails without Dispatch's answer says the page's line in the page's words", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValueOnce(new Error("the page could not build the request"));
  const { unmount } = renderBlockedByEditor();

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

// Each issue of the row is drawn by its key, its status and its title (`IssueKeyLine`), so the
// row's issues are found by the key each line carries (`data-sidebar-issue`).
test("a blocked-by that is set can be changed and cleared from its row", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, blocked_by: ["CORE-2"] });
  const { unmount } = renderBlockedByEditor();

  try {
    await waitFor(() => expect(blockerLink("CORE-2")).toBeInTheDocument());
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
    // The editor closes on a landing, and the written list is what the row draws.
    await waitFor(() =>
      expect(screen.queryByLabelText("Issues CORE-1 waits on")).not.toBeInTheDocument()
    );
    await waitFor(() => expect(blockerLink("CORE-3")).toBeInTheDocument());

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

// The refusal is drawn in the editor and nowhere else, so a reader who closed the editor while
// the save was out was shown no refusal at all. Cancel and Escape wait for the answer, and
// Cancel says so: it is drawn and announced as held for as long as the save is out, rather than
// as a control whose press does nothing. An Escape held so is still the editor's, in the box or
// on Cancel, and goes no further: the editor stops it where it takes it (`closesOnEscape`), so
// no Escape it held reaches the window, where `main`'s editor let it through marked taken.
test("the blocked-by editor refuses Cancel and Escape while the save is out", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const escapes = watchEscapes();
  const { unmount } = renderBlockedByEditor();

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
      escapes.pressed.map((event) => event.defaultPrevented),
      "an Escape the editor held while its save is out was not marked taken"
    ).toEqual([true, true]);
    expect(
      escapes.taken,
      "an Escape the editor held while its save is out reached the page's keys"
    ).toEqual([]);

    // The answer closes it, which is the one thing that may.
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

// A refusal belongs to the attempt that earned it. The editor held the last one until the next
// save started, so opening it again drew a refusal of a list the reader had already dropped.
test("the blocked-by editor opened again draws no refusal from the attempt before", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    )
  );
  const { unmount } = renderBlockedByEditor();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
    await user.paste("CORE-9");
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    expect(await screen.findByRole("alert")).toHaveTextContent("There is no issue CORE-9.");
    // The answer gives Cancel back: the editor is the reader's to leave again. A refused Cancel
    // is `aria-disabled` rather than `disabled`, so both are read.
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

// Escape in the blocked-by box is the editor's: it closes it and is taken there, so the phone's
// sheet, which closes on an Escape no control took (`useDialog.ts`), stays open. The editor stops
// the press where it takes it (`closesOnEscape`), so none reaches the window unmarked.
test("Escape in the blocked-by box closes its editor and goes no further", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const escapes = watchEscapes();
  const { unmount } = renderBlockedByEditor();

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
      escapes.pressed.map((event) => event.defaultPrevented),
      "Escape in the blocked-by box was not marked taken"
    ).toEqual([true]);
    expect(
      escapes.taken,
      "Escape in the blocked-by box reached the page's keys, which close a phone's sheet"
    ).toEqual([]);
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

// An Escape that ends an IME composition - marked `isComposing`, or sent unmarked with keyCode 229
// after the composition's end, as Safari sends it (WebKit bug 165004) - gives up what the reader
// was composing, and the blocked-by editor closed on it, with the list typed into it. The editor
// leaves the marked press alone, unmarked, as the page's other editors do, and marks Safari's
// taken, so no enclosing Escape takes it either (`closesOnEscape`); a plain Escape still closes
// it. The editor stops the plain press where it takes it, so of the three only the input
// method's two reach the window.
test("an Escape that ends an IME composition leaves the blocked-by editor open with its list", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const escapes = watchEscapes();
  const { unmount } = renderBlockedByEditor();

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
      escapes.pressed.map((event) => event.defaultPrevented),
      "the editor marked an Escape pressed in a composition taken, or left Safari's or a plain one unmarked"
    ).toEqual([false, true, true]);
    expect(
      escapes.taken,
      "the editor let the plain Escape it took reach the page's keys, or stopped an input method's"
    ).toEqual([false, true]);
  } finally {
    escapes.stop();
    unmount();
    restore();
  }
});

test("Escape on the blocked-by Save or Cancel closes its editor alone, with the focus back on its Add", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderBlockedByEditor();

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

// The box goes with the editor, so leaving it - by Cancel or by a save that lands - gives the
// focus back to the control that opened it, not to the page.
test("leaving the blocked-by editor gives the focus back to its Add or Edit", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderBlockedByEditor();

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

// On a closed issue the Blocked by row draws no control. Closing its editor gives the focus
// to the first issue the row waits on. Where it waits on none, the focus stays on the page:
// the sidebar's group headings take no focus (the design's 11.2).
test("on a closed issue, leaving the blocked-by editor focuses its first issue, or leaves the focus on the page if there is none", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderBlockedByEditor();

  try {
    await user.click(
      await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
    );
    await screen.findByLabelText("Issues CORE-1 waits on");
    drawIssue(getIssue, queryClient, closedIssue);
    await user.keyboard("{Escape}");
    expect(
      document.activeElement,
      "Escape on a closed issue with no blocker moved the focus away from the page"
    ).toBe(document.body);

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
    ).toBe(blockerLink("CORE-3"));
  } finally {
    unmount();
    restore();
  }
});

// The editor's Save and Cancel are held while its save is out, never disabled, so the reader's
// own save keeps the focus in the editor until it lands, and the editor hands that focus back to
// the row's control as it closes (the rows above). A focus on the page's body as the save lands
// says only that a control went, not who took it: here the reader moved to the parent's link
// while the save was out, and another session cleared the parent, which took the link away. The
// editor closing as the save lands leaves that focus on the body, as every page of Dispatch
// leaves a loss no act of the reader's caused, rather than taking it for the save's own.
test("a blocked-by save that lands after a live update took away the control the reader moved to leaves the focus on the body", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockImplementation(async (key) => ({
    ...issue,
    key,
    parent: key === issue.key ? "CORE-2" : null,
  }));
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const { queryClient, unmount } = renderBlockedByEditor();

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
      name: /\bCORE-2\b/u,
    });
    expect(parentLink).toHaveAttribute("href", "/issues/CORE-2");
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

// Each refusal of a blocked-by list is a sentence in the page's words, with the key the refusal
// is about inside it as the reader's own text: a key Dispatch knows no issue for, the issue
// itself, and a list longer than an issue waits on.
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
  // Any other answer is none of these refusals, and is said as it was before: the server's own
  // words, or the page's line for a save that never reached it.
  expect(
    blockedByRefusal(new ApiError(500, { code: "INTERNAL", error: "boom" }), "CORE-1", ["CORE-2"])
  ).toBeUndefined();
});

// A list that would make the issue wait on itself through the issues it waits on, its parent or
// its children is refused as `DEPENDENCY_CYCLE`, whose message names the field by its wire token
// (`CORE-1 would wait on itself through blocked_by and parent links`). It is said in the page's
// words as the other refusals are, with the issue the server names as the reader's own text; a
// chain too long for the server to follow names none.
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
});

// A control busy with its own write refuses a press (`aria-disabled`) but keeps the focus, and a
// close made elsewhere takes nothing from it: the blocked-by editor stays open on a closed issue
// while its save is out, and the focus a reader had on its Save stays there.
test("a close made elsewhere leaves the focus on the blocked-by editor's Save while its save is out", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  // The save is held out for the whole case.
  patchIssue.mockImplementationOnce(() => new Promise(() => undefined));
  const { queryClient, unmount } = renderBlockedByEditor();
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

// The Review group draws its controls once what stands above it has landed
// (`IssueSidebarGroups`'s `useSettledAboveIt`), and that answer never goes back: once it is
// given, the group watches the sidebar's column no longer. The observer it kept there restarted
// a timer at every resize for the life of the page, to give the same answer again.
test("the Review group stops watching the sidebar's column once its controls are drawn", async () => {
  const sizes = installResizeObserver();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const review = await screen.findByTestId("issue-review");
    const column = review.closest(ISSUE_SIDEBAR_SELECTOR);
    expect(column, "the Review group stands in no column of the sidebar").not.toBeNull();
    await waitFor(() => expect(review.querySelector("[data-approval-loading]")).toBeNull());
    expect(
      sizes.observed().includes(column as Element),
      "the settled Review group still watches the sidebar's column"
    ).toBe(false);
  } finally {
    unmount();
    restore();
    sizes.restore();
  }
});
/** How many entries each list of `MANY_ENTRIES` holds: two pages of 20 and five entries more. */
const MANY = 2 * PAGE_SIZE + 5;

/** `count` names, `stem` and a number from 1, padded so that they sort as they are numbered. */
function numbered(stem: string, count: number): string[] {
  return Array.from(
    { length: count },
    (_, index) => `${stem}${String(index + 1).padStart(2, "0")}`
  );
}

/** The fixture's issue with `MANY` entries in each list of unbounded length its rows of Details
 *  draw: its pull requests, its other links, its components (25 live and the rest retired, which
 *  the row draws after them as one list), and its documents. */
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

/** `MANY` pins of the reader's: comments of the issue, and lines of its history after them, which
 *  Pinned lists as one list. */
const MANY_PINS = [
  ...numbered("00000000-0000-4000-8000-0000000000", PAGE_SIZE + 5).map((id) =>
    conversationItemId("comment", id)
  ),
  ...Array.from({ length: MANY - PAGE_SIZE - 5 }, (_, index) => eventItemId({ id: 900 + index })),
];

/** The reads of Details of `MANY_ENTRIES`, with the reader's `MANY_PINS` and `MANY` issues waiting
 *  on it, each link's read of GitHub answered, and the project's architecture read; the call that
 *  puts every read back. */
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
    // A reference with no head, so a pull request's read reads no checks after it.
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

/** One list of Details that `MANY_ENTRIES` fills: the box it and its Show more are drawn in, and
 *  each entry it draws, in order. */
interface PagedList {
  readonly box: () => HTMLElement;
  readonly entries: () => readonly Element[];
}

/** The one list of unbounded length the page still pages 20 at a time. The sidebar's own rows
 *  cap their lists instead, each with a "+N, show all" control (`CappedGroup`, `listMax`), since
 *  each group is one short column and "Every group shows even when a value is empty, as
 *  GitHub's does" (the design's 11.2): so Blocks, Pull request, Links, Components and Files and
 *  documents are no longer read here. */
const PAGED_LISTS: readonly (readonly [string, PagedList])[] = [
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

// Each list of unbounded length draws its first 20 entries and, under them, Show more, which says
// how many entries are left. A press keeps the entries drawn, draws the next 20 and moves the focus
// to the first of them, whether the control stays or goes, rather than let it fall to the page; the
// control goes once every entry is drawn. A list drawn from two sources - a component and a
// retired one, a pinned comment and a pinned line of the history - is one list, whose pages run
// on from one source into the other and whose count is of both.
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

/** What references the issue, at the foot of the page under the body, where the design moved
 *  it (its 11.3): the cases below draw it beside the sidebar, as the page draws it. */
const referencedByAtTheFoot = (details: IssueDetails) => <IssueReferencedBy issue={details} />;

// The page draws its own control of Referenced by: the application's `ReferencedByToggle` is in
// its link blue, one sky-blue control among the quiet controls of the page's foot.
test("Referenced by's control is in the page's quiet grey, opens the list and reads the count", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const { unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);

  try {
    const toggle = await screen.findByRole("button", { name: referencedByControlName(undefined) });
    expect(toggle, "Referenced by's control is not in the page's quiet grey").toHaveClass(
      ...textSecondaryHoverToPrimary.split(" ")
    );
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

// At the foot of the page, Referenced by's line stands while the list holds no answer, as each
// line of the page's own does, and its Retry keeps the focus while the read it sent is out: it
// reads `aria-disabled` there rather than turning disabled, which in Chromium drops the focus to
// the page's body, and a second press joins the read that is out.
test("at the foot of the page, Referenced by's Retry keeps the focus while the read it sent is out, and a second press sends none", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  // The list reads what references the issue with no kind, and its first read fails; Blocks reads
  // one kind of it.
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? Promise.reject(readFailure()) : Promise.resolve(NOTHING_REFERENCES)
  );
  const listReads = () =>
    getReferences.mock.calls.filter(([to, options]) => to === reference && options === undefined)
      .length;
  const { unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);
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

// Where the list's first read failed, the reader presses Retry by keyboard and its read is out: the
// list holds no answer, so its line stands, with Retry refusing a press as its read is out, and the
// line takes the place of the list's loading line, as each line of the page's own does while its
// Retry's read is out. Drawing both would say at once that the list failed and that it loads.
test("at the foot of the page, Referenced by's line stands without the list's loading line while its Retry's read is out", async () => {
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

// Where the list's first read failed, a press of Referenced by's Retry reads it again, and the line
// stays, with the focus the reader left on Retry, while that read is out. Once it answers with
// nothing to list the line goes: that press is the reader's, so the focus goes on in the row, and
// since the list draws no link, to Referenced by's own control, which opens and closes the list.
test("at the foot of the page, Referenced by's Retry, pressed after the list's first read failed, hands its focus to Referenced by's control once the list answers with nothing", async () => {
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

// The page draws Referenced by's control only at a count above 0, and a list the reader opened
// stays open as the count the page draws falls to 0, as another session's change makes it. A
// press of the list's Retry there takes its line away once the read it sent answers, here with
// nothing to list. The row then holds no control of its own - at a count of 0 the page draws
// the count as words, since a count of zero is a fact and not an affordance
// (`IssueReferencedBy`) - so the focus stays on the page's body, as it does wherever nothing
// answers a loss.
test("at the foot of the page, Referenced by's Retry pressed at a count of 0 leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  // The list reads what references the issue with no kind; Blocks reads one kind of it.
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? Promise.reject(readFailure()) : Promise.resolve(NOTHING_REFERENCES)
  );
  const { queryClient, unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);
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
      "Retry's read answered at a count of 0, where the row draws no control, and the focus left the page's body"
    ).toBe(document.body);
  } finally {
    stopBlurring();
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

/**
 * The page's foot with Referenced by's list, whose reads fail until `answerList` says otherwise;
 * Blocks reads nothing. `open` opens the list with Referenced by's control, which it returns, and
 * the list's first read fails, so the list draws its line and Retry over no list. `listKey` is the
 * key the list is read under, and `readListAgain` reads it again as an event about the issue's
 * references reads it. `restore` takes the page off and puts the spies back.
 */
function referencedByDetails() {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const listKey = ["references", "to", buildDispatchReference({ key: "CORE-1", kind: "issue" })];
  let listAnswer = (): Promise<GraphReferences> => Promise.reject(readFailure());
  // The list reads what references the issue with no kind; Blocks reads one kind of it.
  const getReferences = spyOn(api, "getReferences").mockImplementation((_to, options) =>
    options === undefined ? listAnswer() : Promise.resolve(NOTHING_REFERENCES)
  );
  const { queryClient, unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);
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

// Where the list's first read failed, its line stands, and Retry keeps the focus while the read it
// sent is out. Once that read answers the line goes, with the focus on Retry; the reader's press
// took it away, so the focus goes on to the list's first link.
test("at the foot of the page, Referenced by's Retry hands its focus to the list's first link once the read it sent answers", async () => {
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

// The line goes too once an event reads the list again and that read answers. That is no press
// of the reader's, so the focus they left on Retry stays on the page's body.
test("at the foot of the page, Referenced by's line, gone as an event's read of the list answers, leaves the focus its Retry held on the page's body", async () => {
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

// A press of Retry whose read fails again takes nothing away: the line stays, with the focus on
// Retry. Once an event then reads the list again and that read answers, the line goes, and that
// is no press of the reader's, so the focus stays on the page's body.
test("at the foot of the page, Referenced by's Retry whose read failed again hands nothing on once an event's read of the list answers", async () => {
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

// Inside Details the list says its read failed only while it holds no answer, as Details says each
// of its own reads failed: a read of the list that fails after it answered - on an event, or a
// window focus - keeps that answer drawn and draws no line over it, since nothing the list draws
// is missing.
test("at the foot of the page, a refresh that fails over the list Referenced by holds keeps the list and draws no line", async () => {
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

// Outside the new issue page Referenced by is as on every other page: a read that fails after the
// list answered draws its line over that list, and Retry is held while the read it sent is out,
// never disabled, as it is in Details.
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

// References now belongs to the page footer, not to the removed Details section. Closing its
// disclosure unmounts the enabled list reader; reopening restores the list from its cache.
test("closing the footer's Referenced by list stops its read, and Details does not own its disclosure", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, referenced_by_count: 3 });
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const { queryClient, redraw, unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);
  const listReaders = () =>
    (
      queryClient.getQueryCache().find({ exact: true, queryKey: ["references", "to", reference] })
        ?.observers ?? []
    ).filter((observer) => observer.options.enabled !== false).length;
  try {
    const toggle = await screen.findByRole("button", { name: referencedByControlName(undefined) });
    await user.click(toggle);
    const list = await screen.findByRole("region", { name: "Referenced by" });
    expect(listReaders()).toBe(1);
    await user.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(list).not.toBeInTheDocument();
    expect(listReaders()).toBe(0);
    await user.click(toggle);
    const reopened = await screen.findByRole("region", { name: "Referenced by" });
    expect(listReaders()).toBe(1);
    redraw({ ...OPEN_DRAWER, open: false });
    expect(screen.getByRole("region", { name: "Referenced by" })).toBe(reopened);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    redraw(OPEN_DRAWER);
    expect(screen.getByRole("region", { name: "Referenced by" })).toBe(reopened);
    expect(listReaders()).toBe(1);
    unmount();
    expect(listReaders()).toBe(0);
  } finally {
    unmount();
    getReferences.mockRestore();
    restore();
  }
});

// The Parent, Blocked by and Blocks rows draw each issue they name from that issue's own read
// (`IssueParentDetails`, `IssueKeyList`), which events keep fresh, and take Blocks' keys from the
// issue's read; the footer's Referenced by list and the projects the Repository row reads are kept
// fresh by events too. So a window focus past the app's 30 s staleness reads none of them again,
// and the rows send no read of the references or of the titles beside the issues' own. The
// reader's state keeps the app's defaults, so its second read shows the focus was handled.
test("in the sidebar and footer, a window focus past 30 s reads no blocker's title, Blocks, Blocks' titles, Referenced by or project again", async () => {
  const user = userEvent.setup();
  const { getIssue, getMyState, restore } = stubIssueApi();
  const parentTitle = "Plan the release";
  const blockerTitle = "Fix the release build";
  const waiterTitle = "Wire the release";
  getIssue.mockImplementation(async (key) => {
    if (key === "CORE-7") return { ...issue, key, title: parentTitle };
    if (key === "CORE-3") return { ...issue, key, title: blockerTitle };
    if (key === "CORE-12") return { ...issue, key, title: waiterTitle };
    return {
      ...issue,
      blocked_by: ["CORE-3"],
      blocks: ["CORE-12"],
      parent: "CORE-7",
      referenced_by_count: 3,
    };
  });
  const issueReads = (key: string) => getIssue.mock.calls.filter(([read]) => read === key).length;
  const blocker = buildDispatchReference({ key: "CORE-3", kind: "issue" });
  const waiter = buildDispatchReference({ key: "CORE-12", kind: "issue" });
  const titles = spyOn(api, "getReferenceTargets").mockResolvedValue({ targets: [] });
  const titleReads = (address: string) =>
    titles.mock.calls.filter(([refs]) => refs.includes(address)).length;
  const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
  const getReferences = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: "CORE-1", issue_key: "CORE-1", kind: "issue", ref: reference }),
  });
  const blocksReads = () =>
    getReferences.mock.calls.filter(
      ([to, options]) => to === reference && options?.kind === "blocked_by"
    ).length;
  // The Referenced by list's read, which names no kind of reference (`referencesQuery`).
  const listReads = () =>
    getReferences.mock.calls.filter(([to, options]) => to === reference && options === undefined)
      .length;
  const client = appClient();
  const { unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER, client);

  try {
    await user.click(
      await screen.findByRole("button", { name: referencedByControlName(undefined) })
    );
    await waitFor(() => {
      expect(
        detailsRow(PROPERTY_LABELS.parent).querySelector('[data-sidebar-issue="CORE-7"]')
      ).toHaveTextContent(parentTitle);
      expect(blockerLink("CORE-3")).toHaveTextContent(blockerTitle);
      expect(
        detailsRow(PROPERTY_LABELS.blocks).querySelector('[data-sidebar-issue="CORE-12"]')
      ).toHaveTextContent(waiterTitle);
      expect(issueReads("CORE-7")).toBe(1);
      expect(issueReads("CORE-3")).toBe(1);
      expect(issueReads("CORE-12")).toBe(1);
      expect(listReads()).toBe(1);
      expect(api.listProjects).toHaveBeenCalledTimes(1);
      // The live Legion query waits on /ws/live, which this setup never opens: reads alone settle.
      expect(client.isFetching({ predicate: (query) => !isLiveQuery(query) })).toBe(0);
    });
    expect(titleReads(blocker), "Blocked by read its issue's title apart from the issue").toBe(0);
    expect(blocksReads(), "Blocks read what waits on the issue apart from the issue").toBe(0);
    expect(titleReads(waiter), "Blocks read its issue's title apart from the issue").toBe(0);
    await focusPastStaleness(client);
    await waitFor(() => expect(getMyState).toHaveBeenCalledTimes(2));
    expect(issueReads("CORE-7"), "a window focus read the parent, and its title, again").toBe(1);
    expect(
      issueReads("CORE-3"),
      "a window focus read the issue this one waits on, and its title, again"
    ).toBe(1);
    expect(
      issueReads("CORE-12"),
      "a window focus read the issue that waits on this one, and its title, again"
    ).toBe(1);
    expect(titleReads(blocker), "a window focus read Blocked by's title apart").toBe(0);
    expect(blocksReads(), "a window focus read what waits on the issue apart").toBe(0);
    expect(titleReads(waiter), "a window focus read Blocks' title apart").toBe(0);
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

/** No priority is live: the read the Advances row makes, answered empty. */
const noLivePriorities = {
  empty: "No priority is live now, so the list is empty.",
  priorities: [],
  priority_work_parked: { by_priority: {}, count: 0, issues: [] },
  work_under_no_priority: { by_project: {}, count: 0, issues: [] },
};

/** One priority is live, which the picker of an issue that advances none offers. */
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

// On an issue that advances no priority, the Advances row draws the control that adds one
// ("Add a priority to" followed by the key), as the Add menu's Advances used to press.
// It opens the
// priorities' picker with the focus in its search box; Escape closes the picker, gives the focus
// back to that control and writes nothing.
test("the Advances row's control opens the priorities' picker with the focus in its search box, and Escape gives the focus back and writes nothing", async () => {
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
    await user.click(await screen.findByRole("button", { name: addPriorityControlName("CORE-1") }));
    expect(
      await screen.findByRole("combobox", { name: CONTROL_LABELS.priority_to_advance }),
      "the row's control opened no priorities' picker"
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

/** "Evals collecting data now" in the priorities' picker, once the picker is open and the read of
 *  the priorities has answered. The picker's list is portalled to the page's body, and is found
 *  there by its name, which no other control carries. */
async function evalsOption(): Promise<HTMLElement> {
  const listbox = await screen.findByRole("listbox", { name: "Priorities options" });
  return within(listbox).findByRole("option", { name: /Evals collecting data now$/ });
}

/** The issue of the case above: a value for every property but Advances, so Add's one entry is
 *  Advances, and Add is drawn exactly while the Add a priority control takes a press. */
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

// The Advances row's picker at the cap refuses one priority more: it ticks none past it, says
// why, and closing it writes nothing. The trigger is drawn at the cap too, since it takes a
// priority off as well as adding one.
test("the Advances row's picker at the cap ticks no priority more, says why and writes nothing", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(oneLivePriority);
  getIssue.mockResolvedValue({
    ...advancesOnly,
    advances: Array.from({ length: MAX_ISSUE_ADVANCES }, (_, index) => ({
      id: `priority-${index + 1}`,
      inherited: false,
    })),
  });
  const { unmount } = renderDetails();
  try {
    const row = await waitFor(() => detailsRow(PROPERTY_LABELS.advances));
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

/** The name of the text the Due date row draws in its box's place for `day`, or for none. */
function dueDateTextName(day: string | null): string {
  return dueDateTextControlName("CORE-1", { dueDate: day, words: CONTROL_NAME_WORDS });
}

test("Opened by omits terminal icon-font glyphs and keeps the author's words and emoji", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({
    ...issue,
    created_by: {
      id: "terminal-author",
      kind: "session",
      origin: { session_title: "\uE000\u{F01BC}\u{100000} CACHE 🦉" },
    },
  });
  const { unmount } = renderDetails();
  try {
    // The wait reads the author's words alone, so a glyph left before them fails the check
    // after it rather than a wait for words drawn whole.
    await waitFor(() => expect(detailsRow("Opened by").textContent).toContain("CACHE 🦉"));
    const opened = detailsRow("Opened by");
    expect(opened.textContent).not.toMatch(/\p{Co}/u);
    within(opened).getByText("CACHE 🦉", { exact: true });
    expect(opened.querySelector("time")).not.toBeNull();
  } finally {
    unmount();
    restore();
  }
});

// The day the issue is due is a row of Where it sits, beside the children's progress: directly
// after All under it and before the Checklist, with the issue's day as its value. `main` drew it
// in Details beside the issues this one waits on; Details is gone and the sidebar's groups hold
// every property now (the design's 11.2 and 11.7), so the day stands with the other counts and
// dates of the work.
test("Where it sits draws Due date between All under it and the Checklist", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, due_date: "2026-12-03" });
  const { unmount } = renderDetails();

  try {
    expect(
      await screen.findByRole("button", { name: dueDateTextName("2026-12-03") })
    ).toHaveTextContent("2026-12-03");
    const row = detailsRow(PROPERTY_LABELS.due_date);
    expect(row.previousElementSibling, "Due date is not drawn directly after All under it").toBe(
      detailsRow("All under it")
    );
    expect(row.nextElementSibling, "Due date is not drawn directly before the Checklist").toBe(
      detailsRow("Checklist")
    );
    expect(
      row.closest("[data-sidebar-group]")?.getAttribute("data-sidebar-group"),
      "Due date is not a row of Where it sits"
    ).toBe("Where it sits");
  } finally {
    unmount();
    restore();
  }
});

// An issue with no due date reads "None" in its row, a button whose press draws the date box in
// its place, with the focus in it. `main` also reached that press from the Add menu; no page
// draws that menu now, since every group of the sidebar shows and a property with no value reads
// None (the design's 11.2), so the row's own text is the one way to the box.
test("the Due date row of an issue with no day reads None, whose press opens the box", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const none = await screen.findByRole("button", { name: dueDateTextName(null) });
    expect(none, "the empty Due date row does not read None").toHaveTextContent(
      CONTROL_LABELS.none
    );
    expect(
      detailsRow(PROPERTY_LABELS.due_date).contains(none),
      "None is not drawn in the Due date row"
    ).toBe(true);
    expect(
      screen.queryByLabelText(dueDateControlName("CORE-1")),
      "the empty Due date row draws its box before None is pressed"
    ).not.toBeInTheDocument();
    await user.click(none);
    const box = await screen.findByLabelText(dueDateControlName("CORE-1"));
    await waitFor(() => expect(box, "None's press put no focus in the date box").toHaveFocus());
    expect(none, "None's press left it drawn beside the box").not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

// A day Dispatch takes for no day of the calendar (`DUE_DATE_INPUT`) is said in the row in the
// page's own sentence, not in Dispatch's message, which names the field by its wire token, and
// with no Retry, since the same day sent again would be refused again. The row draws the day
// Dispatch last confirmed, none, again.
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

// Dispatch refuses the due date of a closed issue (`ISSUE_CLOSED`), so a closed issue's row draws
// its day as text, with no box and nothing that would open one; and a day still out as the issue
// closes is refused with no Retry, which Dispatch would refuse again.
test("a closed issue's due date row offers no box and no Retry", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...closedIssue, due_date: "2026-12-03" });
  let view = renderDetails();

  try {
    await screen.findByText("2026-12-03");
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

    // The issue closes while the write is out, and Dispatch refuses the write for it.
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

/** That `alert`, a failure said in `row` of the sidebar, is the page's own line
 *  (`details-error.tsx`): in the page's colour for what failed, with nothing in the line in a
 *  colour that is not the page's (`offPageColours`), as the shared `QueryError`'s danger colour
 *  is not, and with the page's Retry. The row around it is the sidebar's, drawn the same on both
 *  issue pages (`IssueSidebar.tsx`'s `SidebarRow`), so its label and its value box wear the
 *  application's colours rather than the page's and are not read here; the panel that drew this
 *  row in the page's own colours is gone (the design's 11.7). */
function expectPageFailure(row: HTMLElement, alert: HTMLElement): void {
  expect(alert, "the failure is not in the page's colour for what failed").toHaveClass(
    pageFailedText
  );
  expect(
    offPageColours(PROPERTY_LABELS.repository, [alert, ...alert.querySelectorAll("*")]).offenders,
    "the line draws the failure in a colour that is not the page's"
  ).toEqual([]);
  expect(
    within(row).getByRole("button", { name: CONTROL_LABELS.retry }),
    "Retry is not drawn as the page's control"
  ).toHaveClass(pageHeaderControl);
}

// A repository Dispatch refuses is said in the Repository row as Details says its own failures
// (`expectPageFailure`), in Dispatch's words, and its Retry makes the refused pick again.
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

// A refused repository's line offers its Retry while the issue is open. With the reader's focus
// on that Retry, a close made in another session takes it away, as a closed issue's line offers
// none. The reader pressed nothing on that line, so the focus stays on the page's body.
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

// A press of a refused repository's Retry clears the refusal as it sends the pick again, so the
// line and its Retry go at the press, and the focus of a reader who pressed Retry by keyboard
// went with them to the page's body. It goes to the row's box instead, which the row draws while
// the write is out, and from there to the row's text once the repository lands.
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

    // Dispatch answers the write, and every read of the issue after it, with the issue's own
    // repository as the one it resolves to.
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

// A repository still out as the issue closes is refused (`ISSUE_CLOSED`): Dispatch writes no
// repository of a closed issue, so the refusal is said with no Retry, which Dispatch would refuse
// again.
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

    // The issue closes while the write is out, and Dispatch refuses the write for it.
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

// A repository pick the reader stopped may have been saved. On an open issue its line says so
// with the Retry that asks again under the same key. A closed issue's row draws no Retry, since
// Dispatch refuses every repository of a closed issue, so there the line says the issue is closed
// rather than offer that Retry.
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

/** The margin's own content, drawn through the fill the details slot put in its slot, as the
 *  shell's Details drawer draws it (`MarginSheet.tsx`'s `SheetBody`). */
function MarginBody(): ReactNode {
  return (
    <FilledMarginSlot fill={useMarginSlotFill()}>
      <p>A thread anchored in the document</p>
    </FilledMarginSlot>
  );
}

/** What a document's editor does to the margin while it is mounted (`ProofDocument.tsx`). */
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

// Details holds no card of the margin while no document's editor is on the page, and while one
// is, the margin's own cards stand above the sections, for a comment on a selection.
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
              <SidebarSlot
                issue={issue}
                place={sidebarPlace()}
                route={{ key: "CORE-1", kind: "issue" }}
              />
            </FollowingReaderActsProvider>
            <MarginBody />
            <DocumentEditor />
          </MarginSlotProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );

  try {
    const groups = await waitFor(detailsPanel);
    expect(
      screen.queryByText("A thread anchored in the document"),
      "the page draws a card of the margin with no document's editor on the page"
    ).not.toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "Open the document" }));
    await screen.findByText("A thread anchored in the document");
    // Where the cards stand in relation to the issue's properties is no longer this file's:
    // the properties are in a sidebar of their own, which the page draws in its own place,
    // where R14's panel held them above the margin's cards (the design's 11.7).

    await user.click(screen.getByRole("button", { name: "Close the document" }));
    await waitFor(() =>
      expect(screen.queryByText("A thread anchored in the document")).not.toBeInTheDocument()
    );
    expect(detailsPanel(), "the sidebar was drawn again when the margin's cards went").toBe(groups);
  } finally {
    view.unmount();
    restore();
  }
});

// A press of the view row changes the address alone, and the sidebar's groups skip that draw
// (`slots/sidebar.tsx`'s `SidebarContents`): an editor the reader opened in a row keeps what
// they typed, while the issue's cache and the document's context still reach the groups.
test("the sidebar keeps its parent editor through a preset switch while cache and document context stay live", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
  const references = spyOn(api, "getReferences").mockResolvedValue(NOTHING_REFERENCES);
  const client = detailsQueryClient();
  const place = sidebarPlace();
  function Sidebar(): ReactNode {
    const { pathname, search } = useLocation();
    const route = parseIssuePath(pathname, search);
    const details = useQuery(issueQuery(issue.key)).data;
    if (route === undefined || details === undefined) return null;
    return (
      <MarginSlotProvider drawsSlot>
        <SidebarSlot issue={details} place={place} route={route} />
        <MarginBody />
        <DocumentEditor />
      </MarginSlotProvider>
    );
  }
  const view = renderAtBrowserEntry(
    "/issues/CORE-1/plan",
    <AppProviders client={client}>
      <Sidebar />
    </AppProviders>
  );
  try {
    await user.click(
      within(await drawnRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: SET_PARENT_IN_ROW,
      })
    );
    const editor = await screen.findByLabelText(PROPERTY_LABELS.parent);
    await user.type(editor, "CORE-9");
    view.follow("/issues/CORE-1/spec");
    expect(screen.getByLabelText(PROPERTY_LABELS.parent)).toHaveValue("CORE-9");

    drawIssue(getIssue, client, { ...issue, due_date: "2026-12-03" });
    expect(
      await screen.findByRole("button", { name: dueDateTextName("2026-12-03") })
    ).toHaveTextContent("2026-12-03");
    expect(screen.getByLabelText(PROPERTY_LABELS.parent)).toHaveValue("CORE-9");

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
    await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", { name: /CORE-9/ });
  } finally {
    view.unmount();
    place.box.remove();
    references.mockRestore();
    priorities.mockRestore();
    restore();
  }
});

// The Labels group draws its name one time: its heading. The group of an issue with no label
// draws a control that adds the first label, whose visible word is not the heading again, which
// would read "Labels Labels". The panel's row drew "None" as its value beside that control; the
// group draws the control alone, as the Advances row draws "Add a priority when none" (the
// design's 11.2), since the words on the control already say the group holds nothing.
test("the Labels group of an issue with no label draws its name one time", async () => {
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const row = await waitFor(() => rowAt("labels"));
    const control = within(row).getByRole("button", {
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    expect(control, "the Labels group with no label draws no Edit labels").toBeEnabled();
    expect(control, "the Labels group's control is busy, and takes no press").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(
      (row.textContent ?? "").split(PROPERTY_LABELS.labels).length - 1,
      "the Labels group draws its name two times on an issue with no label"
    ).toBe(1);
  } finally {
    unmount();
    restore();
  }
});

/** The issue page's scope of keys, pushed as the page pushes it (`useIssueKeymap.ts`), so a key
 *  the details slot binds in that scope is read. */
function IssueKeys(): null {
  useKeymapScope("issue");
  return null;
}

/** The details slot and the margin's own content in a column, under the issue page's keys
 *  (`IssueKeys`), so the key `l` reads the labels' control the slot draws for `details`. */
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
                <SidebarSlot
                  issue={details}
                  place={sidebarPlace()}
                  route={{ key: "CORE-1", kind: "issue" }}
                />
              </FollowingReaderActsProvider>
              <MarginBody />
            </MarginSlotProvider>
          </MarginProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

/** Whether the key `l` is on, as the list of keys says it. */
function labelsKey(): boolean | undefined {
  return appKeymap.describe().find((entry) => entry.id === "labels")?.enabled;
}

// On an issue with no label the labels' control is named for adding one (`labelsControlName`),
// and the key `l` finds it by that name. While `l` looked for "Edit labels" it did nothing on
// such an issue. (The Add menu's Labels, which found it by the same name, is gone with the menu:
// the design's 11.2, "Every group shows even when a value is empty, as GitHub's does".)
test("on an issue with no label, the key l reaches the labels control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  // The labels' popover reads the project's issues for the labels it offers.
  const listIssues = spyOn(api, "listIssues").mockResolvedValue([]);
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
    listIssues.mockRestore();
    restore();
  }
});

// While a save of the labels is out, the labels' control is named for it ("Saving labels of
// CORE-1", `labelsControlName` given the page's `ANSWER_LINES`), and the key `l` finds it by that
// name; the control is then busy, `aria-disabled` and refusing to open, so `l` is off until the
// save lands. While `l` read only `disabled`, the list of keys named it enabled for the length of
// the save and the key pressed a control that opened nothing.
test("while the labels are saving, the key l is off, and on again once the save lands", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  // The labels' popover reads the project's issues for the labels it offers.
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

// The labels' control stands in the sidebar's Labels group, which the page always draws (the
// design's 11.2), so `l` is on wherever that control takes a press: it no longer opens a panel
// before it presses. An element around the group that hides it or takes it out of reach still
// turns the key off (`usableControl`).
test("l is on while the sidebar draws the labels control, and off while its group is hidden or inert", async () => {
  const { restore } = stubIssueApi();
  const view = renderWithKeys(issue);

  try {
    const row = await waitFor(() => rowAt("labels"));
    const control = within(row).getByRole("button", {
      name: labelsControlName("CORE-1", { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    expect(control, "the Labels group draws no enabled labels control").toBeEnabled();
    expect(control, "the labels control is busy, and takes no press").not.toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(labelsKey(), "l is off while the sidebar draws the labels control").toBe(true);
    for (const attribute of ["hidden", "inert"]) {
      row.setAttribute(attribute, "");
      expect(labelsKey(), `l is on while the Labels group is ${attribute}`).toBe(false);
      row.removeAttribute(attribute);
      expect(labelsKey(), `l is not on again once the Labels group is no longer ${attribute}`).toBe(
        true
      );
    }
  } finally {
    view.unmount();
    restore();
  }
});

/** The sidebar as the page draws it from 761 to 1279 px (`IssueOutlinePage`): folded to the one
 *  line of its group names, which a press opens and closes, with the groups drawn into the box
 *  that line holds, hidden while it is folded (`SidebarFold`). */
function FoldedSidebar({ details }: { details: IssueDetails }): ReactNode {
  const [open, setOpen] = useState(false);
  const [box, setBox] = useState<HTMLElement | null>(null);
  return (
    <>
      <SidebarFold onOpenChange={setOpen} open={open} slot={setBox} />
      <SidebarSlot
        issue={details}
        place={{ box, report: null }}
        route={{ key: "CORE-1", kind: "issue" }}
      />
    </>
  );
}

// A folded sidebar keeps its groups on the page, in a box it hides, and `l` reads a control
// under a hidden element as one that takes no press (`usableControl`): the key stays off while
// the reader leaves the sidebar folded, and is on again once a press opens it.
test("l is off while the sidebar is folded, and on again once it opens", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <FollowingReaderActsProvider>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>
            <IssueKeys />
            <MarginProvider>
              <MarginSlotProvider drawsSlot>
                <FoldedSidebar details={issue} />
                <MarginBody />
              </MarginSlotProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </FollowingReaderActsProvider>
    </MemoryRouter>
  );

  try {
    const fold = await screen.findByRole("button", { name: /Labels/u });
    await waitFor(() => rowAt("labels"));
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(labelsKey(), "l is on while the sidebar is folded").toBe(false);
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
    expect(labelsKey(), "l is not on again once the sidebar opens").toBe(true);
    await user.click(fold);
    expect(labelsKey(), "l is on again while the sidebar is folded").toBe(false);
  } finally {
    view.unmount();
    restore();
  }
});

// Crossing the sidebar's breakpoint changes its portal host, not the reader's visit. The
// opened history and its original unread line must survive that move, even after a newer read
// mark arrives from another tab.
test("moving the sidebar into its fold keeps the opened history and its unread line", async () => {
  const user = userEvent.setup();
  const { getMyState, restore } = stubIssueApi();
  const events = [3, 2, 1].map(
    (seq) =>
      ({
        actor: { id: "planner", kind: "session" },
        created_at: new Date(Date.now() - (4 - seq) * 1000).toISOString(),
        id: seq,
        issue_key: issue.key,
        notify: false,
        payload: {},
        seq,
        type: "issue.claimed",
      }) as DispatchEvent
  );
  const getIssueEvents = spyOn(api, "getIssueEvents").mockImplementation(async (_key, query) =>
    events.filter((event) => query?.after === undefined || event.seq > query.after)
  );
  const client = detailsQueryClient();
  const readTo = (seq: number): UserState => ({
    [issue.key]: { dismissed: [], last_read_seq: seq, pinned: false, seq: 3 },
  });
  getMyState.mockResolvedValue(readTo(1));
  client.setQueryData(userStateQuery().queryKey, readTo(1));
  const column = sidebarPlace().box;
  const fold = sidebarPlace().box;
  const draw = (box: HTMLElement) => (
    <MemoryRouter initialEntries={[`/issues/${issue.key}`]}>
      <FollowingReaderActsProvider>
        <QueryClientProvider client={client}>
          <KeymapProvider>
            <MarginProvider>
              <MarginSlotProvider drawsSlot>
                <SidebarSlot
                  issue={issue}
                  place={{ box, report: null }}
                  route={{ key: issue.key, kind: "issue" }}
                />
              </MarginSlotProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </FollowingReaderActsProvider>
    </MemoryRouter>
  );
  const view = render(draw(column));
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.show_history }));
    const history = await screen.findByTestId("issue-history");
    await within(history).findByLabelText(CONTROL_LABELS.history_unread);
    act(() => client.setQueryData(userStateQuery().queryKey, readTo(3)));
    view.rerender(draw(fold));
    fold.hidden = true;
    view.rerender(draw(fold));
    fold.hidden = false;
    expect(fold.querySelector('[data-testid="issue-history"]')).toBe(history);
    expect(within(history).getByLabelText(CONTROL_LABELS.history_unread)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: CONTROL_LABELS.show_history })).toBeNull();
  } finally {
    view.unmount();
    column.remove();
    fold.remove();
    getIssueEvents.mockRestore();
    restore();
  }
});

// A folded sidebar keeps its groups on the page, in a box it hides (`SidebarFold`), and the
// blocked-by editor's state is the page's (`useSidebarBlockedBy`, held by `SidebarSlot`), which
// stays drawn for the life of the page: a reader who folds the sidebar while the save is out
// finds the editor, the list they typed and the refusal that landed meanwhile when they open it
// again. (`main`'s case closed the panel's Development section, which the sidebar's groups,
// always shown, do not have: the design's 11.2.)
test("folding the sidebar keeps the blocked-by editor, its typed list and a refusal that lands while it is folded", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const saving = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => saving.promise);
  const queryClient = detailsQueryClient();
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <FollowingReaderActsProvider>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>
            <IssueKeys />
            <MarginProvider>
              <MarginSlotProvider drawsSlot>
                <FoldedSidebar details={issue} />
                <MarginBody />
              </MarginSlotProvider>
            </MarginProvider>
          </KeymapProvider>
        </QueryClientProvider>
      </FollowingReaderActsProvider>
    </MemoryRouter>
  );

  try {
    const fold = await screen.findByRole("button", { name: /Labels/u });
    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "true");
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

    await user.click(fold);
    expect(fold).toHaveAttribute("aria-expanded", "false");
    expect(
      screen.queryByRole("textbox", { name: "Issues CORE-1 waits on" }),
      "a folded sidebar still shows the blocked-by editor"
    ).toBeNull();
    saving.reject(
      new ApiError(400, { code: "BLOCKED_BY_INPUT", error: "blocked_by issue CORE-9 not found" })
    );
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));

    await user.click(fold);
    expect(
      screen.queryAllByLabelText("Issues CORE-1 waits on"),
      "folding the sidebar threw away the open blocked-by editor"
    ).toHaveLength(1);
    expect(
      screen.getByLabelText<HTMLInputElement>("Issues CORE-1 waits on").value,
      "folding the sidebar threw away the list typed into the editor"
    ).toBe("CORE-2 CORE-9");
    expect(
      within(detailsRow(PROPERTY_LABELS.blocked_by)).queryByRole("alert")?.textContent,
      "the refusal that landed while the sidebar was folded is drawn nowhere"
    ).toBe("There is no issue CORE-9.");
  } finally {
    view.unmount();
    restore();
  }
});

/** The project's one architecture source, so the components line draws its picker
 *  (`shared-writes.test.ts`'s `architectureSource`). */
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

// On an issue no component is attached to, the components picker's trigger draws "Set
// components" and is named for it inside `NoTooltips` (`componentsControlName` given the
// attachment the line draws), and a press of it opens the picker. (The Add menu's Components,
// which found it by that name, is gone with the menu: the design's 11.2, "Every group shows
// even when a value is empty, as GitHub's does".)
test("on an issue with no component, its row's trigger opens the components picker", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  // The fixture's issue is not attached. A source draws the picker, and the open picker reads
  // the project's architecture for the components it offers.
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

    await user.click(picker);
    await waitFor(() =>
      expect(picker, "the row's trigger did not open the picker").toHaveAttribute(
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

// The components picker stands in Details only while the project has an architecture source, so
// a read of the sources that answers with none takes the picker away while its popover is open:
// the trigger and the popover go together, with the focus in the popover's search box. A read
// that answers is no press of the reader's, so the focus stays on the page's body, as for every
// change the reader did not make.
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

// The Parent row's own control is the one that opens the parent's editor, and the row draws the
// parent's link before it, as the design language's field draws its value first (the design's
// Part 3, 15). The header's "⋯" and the page's own reaches press the row's first control that
// takes a press and is no link (`openSidebarRow`, `firstUsableControlIn`), where the panel
// marked one control as the row's opener (`DETAILS_OPENER_ATTRIBUTE`, gone with the panel's own
// opener): a reach that took the row's first control of any kind would follow the parent's link
// off the page instead of opening the editor.
test("the Parent row's own control is the one that opens its editor, after the parent's link", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();

  try {
    const empty = renderDetails();
    await drawnRow(PROPERTY_LABELS.parent);
    const none = document.querySelector(SIDEBAR_PLACE_OF.parent);
    expect(firstUsableControlIn(none)).toHaveAttribute("aria-label", SET_PARENT_IN_ROW);
    expect(none).toHaveTextContent(CONTROL_LABELS.none);
    empty.unmount();

    getIssue.mockResolvedValue({ ...issue, parent: "CORE-2" });
    const { unmount } = renderDetails();
    // The sidebar draws an issue as one unit - its mark, its key, its status word and its
    // title (`IssueKeyLine`) - so each link is named by its key and what the read adds.
    const link = await screen.findByRole("link", { name: /CORE-2/ });
    const row = link.closest(SIDEBAR_PLACE_OF.parent);
    expect(row, "the parent's link is outside the Parent row").not.toBeNull();
    const control = firstUsableControlIn(row);
    expect(control).toHaveAttribute("aria-label", CONTROL_LABELS.edit_parent);
    expect(
      firstUsableIn(row),
      "the parent's link is not the row's first control of every kind, which the reach passes over"
    ).toBe(link);
    expect(
      (control?.compareDocumentPosition(link) ?? 0) & Node.DOCUMENT_POSITION_PRECEDING,
      "the parent's link stands after the control that edits it"
    ).toBeTruthy();

    await user.click(control as HTMLElement);
    const box = await screen.findByLabelText(PROPERTY_LABELS.parent);
    await waitFor(() => expect(box, "the parent's editor took no focus").toHaveFocus());
    unmount();
  } finally {
    restore();
  }
});

// The parent is set, changed and cleared in its own row, from the control that row draws
// first, where the old page opened its editor from the overflow menu.
test("Details saves a parent from the Parent row's editor", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    await drawnRow(PROPERTY_LABELS.parent);
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: SET_PARENT_IN_ROW,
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
    // The row draws the parent it saved as the way to it.
    const link = await within(detailsRow(PROPERTY_LABELS.parent)).findByRole("link", {
      name: /CORE-9/,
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
    await screen.findByRole("link", { name: /CORE-9/ });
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
    // The row's marked opener, the control the header's Set parent issue presses, sets a parent.
    await waitFor(() =>
      expect(
        firstUsableIn(detailsRow(PROPERTY_LABELS.parent)),
        "the Parent row still offers to edit a parent the issue no longer has"
      ).toHaveTextContent(CONTROL_LABELS.none)
    );
    expect(screen.queryByRole("link", { name: /CORE-9/ })).not.toBeInTheDocument();
  } finally {
    unmount();
    restore();
  }
});

// The editor closes as the save goes out, so a parent Dispatch refuses is said in the row the
// reader saved it from, in Dispatch's own words, and not as the line for a write that failed. The
// focus is back on the row's control by then, so the line is an alert: it is announced as it
// arrives.
test("a parent Dispatch refuses is said in the Parent row with Dispatch's reason", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const reason = "would create a cycle: CORE-1 → CORE-9 → CORE-1";
  patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(409, { code: "PARENT_INPUT", error: reason }))
  );
  const { unmount } = renderDetails();

  try {
    await drawnRow(PROPERTY_LABELS.parent);
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: SET_PARENT_IN_ROW,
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

// A parent save the reader stopped may have been saved. On an open issue its line says saving it
// again sends it as a new write, as the header says it. A closed issue's row draws no control
// that saves a parent, since Dispatch refuses every parent of a closed issue, so there the line
// says the issue is closed rather than offer that save.
test("a stopped parent save says it can be saved anew while the issue is open, and that it is closed once it is", async () => {
  const user = userEvent.setup();
  const { getIssue, patchIssue, restore } = stubIssueApi();
  patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await drawnRow(PROPERTY_LABELS.parent);
    await user.click(
      within(detailsRow(PROPERTY_LABELS.parent)).getByRole("button", {
        name: SET_PARENT_IN_ROW,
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

// The route's save is Details' own write, and inline, so the write store leaves its refusal to
// the row: a route Dispatch refuses is said where it was saved, in Dispatch's words and with
// Retry, as a refused parent is in the Parent row.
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

// A route save the reader stopped may have been saved: the row says so in the header's words for
// a title or a route save, whose Retry is this row's too, rather than that the save failed. A
// closed issue's route line draws no Retry, since Dispatch refuses every route of a closed issue,
// so once another session closes the issue the line says in Details' own sentence that the route
// cannot be saved again, as the parent's and the repository's lines say.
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

// The refusal's line was drawn only while the route's save stood refused, so a press of its Retry
// took the line, and the Retry with it, away while the save it sent again was out: the focus of a
// reader who pressed Retry by keyboard went to the page's body, and stayed there when Dispatch
// refused the route again and the line came back. The line stays, with its Retry holding the
// focus, until the save is answered; a second refusal is drawn afresh with Dispatch's new reason;
// and once the route lands and the line goes, the focus goes to the row's own control rather than
// to the page.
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

// The reader presses the refused route's Retry by keyboard, and while the route it sent is out a
// close made in another session takes the Retry away, as a closed issue's line offers none; the
// line stays while that save is out. The save has not answered and the line did not go, so the
// focus stays on the page's body.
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

    // The route Retry sends is held out for the rest of the case.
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

// The reader presses the refused route's Retry by keyboard, and while the route it sent is out
// another session sets the issue's route to that same route: the draft then holds the issue's own
// route, so the line goes with the focus on its Retry. That reached what the press asked for, so
// Details takes it for the press's answer, and the focus goes on to the row's control rather than
// to the page's body.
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

    // The route Retry sends is held out for the rest of the case.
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

// A refused route stays the draft until the reader leaves the editor, which puts the saved route
// back: the refusal is said while the draft still holds the route Dispatch refused, and not once
// it no longer does, when its Retry would send nothing.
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

// A route still out as the issue closes is refused (`ISSUE_CLOSED`): Dispatch saves no route of
// a closed issue, so the refusal is said with no Retry, which would send nothing, and the row's
// control, disabled now, names the route the issue holds rather than the one refused.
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

    // The issue closes while the save is out, and Dispatch refuses the save for it.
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

// The box an editor of a row holds the focus in goes with the editor, so leaving it - by a save,
// by Cancel or by Escape - gives the focus back to the row's own control, not to the page and
// not to the parent's link, which the Parent row draws before that control.
test("leaving the parent's or the route's editor gives the focus back to its row's control", async () => {
  const user = userEvent.setup();
  const { restore } = stubIssueApi();
  const { unmount } = renderDetails();
  const control = (row: SidebarPlace) => firstUsableControlIn(rowAt(row)) ?? null;

  try {
    await user.click(await screen.findByRole("button", { name: SET_PARENT_IN_ROW }));
    await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
    await user.paste("CORE-9");
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(document.activeElement, "Save parent by Enter left the focus on the page").toBe(
        control("parent")
      )
    );

    await within(rowAt("parent")).findByRole("link", { name: /CORE-9/ });
    await user.click(screen.getByRole("button", { name: CONTROL_LABELS.edit_parent }));
    await user.click(within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.cancel }));
    expect(document.activeElement, "Cancel of the parent's editor left the focus on the page").toBe(
      control("parent")
    );
    // The control's visible word is "Edit", beside the parent's link; its name says what it
    // edits (`IssueParentDetails`, WCAG 2.5.3).
    expect(control("parent")).toHaveAttribute("aria-label", CONTROL_LABELS.edit_parent);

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

// On a closed issue the Parent row draws no control and the route's control is disabled, so
// leaving either editor once the issue had closed under it finds no control of the row that
// takes the focus. The sidebar holds no heading that takes one either - its groups are named by
// plain headings (`SidebarGroup`) - so the focus stays on the page's body, as it does wherever
// nothing answers a loss.
test("on a closed issue, leaving the parent's or the route's editor leaves the focus on the page's body", async () => {
  const user = userEvent.setup();
  const { getIssue, restore } = stubIssueApi();
  const { queryClient, unmount } = renderDetails();

  try {
    await user.click(await screen.findByRole("button", { name: SET_PARENT_IN_ROW }));
    await screen.findByLabelText(PROPERTY_LABELS.parent);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(
      await within(rowAt("parent")).findByRole("button", { name: CONTROL_LABELS.cancel })
    );
    await waitFor(() =>
      expect(screen.queryByLabelText(PROPERTY_LABELS.parent)).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "Cancel of the parent's editor on a closed issue left the page's body"
    ).toBe(document.body);

    drawIssue(getIssue, queryClient, issue);
    await user.click(await screen.findByRole("button", { name: "Messages default to no route" }));
    await screen.findByLabelText(PROPERTY_LABELS.route);
    drawIssue(getIssue, queryClient, closedIssue);
    await user.click(
      await within(rowAt("route")).findByRole("button", { name: CONTROL_LABELS.cancel })
    );
    await waitFor(() =>
      expect(screen.queryByLabelText(PROPERTY_LABELS.route)).not.toBeInTheDocument()
    );
    expect(
      document.activeElement,
      "Cancel of the route's editor on a closed issue left the page's body"
    ).toBe(document.body);
  } finally {
    unmount();
    restore();
  }
});

// While the route's editor is open the row draws no control of its own, so a Retry pressed there,
// whose route then landed, left the focus on the page's body. The focus goes on to the editor's
// box. A close made in another session takes away a Retry the reader did not press, since a closed
// issue's line offers none: that is no press of the reader's, so the focus stays on the page's
// body, as for every change the reader did not make.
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
    // The editor opened again over the refused route, which the line still says.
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

// A close made elsewhere leaves the parent's link on the page, taking a press as before, so it
// takes nothing from a reader's focus on it, and nothing moves that focus. The row keeps its
// Edit parent issue drawn too, disabled, where the panel took it away (the design's 11.2: every
// group shows, and a value a closed issue cannot change says so by its state).
test("a close made elsewhere leaves the focus on the parent's link, which still takes a press", async () => {
  const { getIssue, restore } = stubIssueApi();
  getIssue.mockResolvedValue({ ...issue, parent: "CORE-2" });
  const { queryClient, unmount } = renderDetails();
  const stopBlurring = emulateChromiumFocusFixup();

  try {
    const link = await screen.findByRole("link", { name: /CORE-2/ });
    act(() => link.focus());
    drawIssue(getIssue, queryClient, { ...closedIssue, parent: "CORE-2" });
    await waitFor(() =>
      expect(
        within(rowAt("parent")).getByRole("button", { name: CONTROL_LABELS.edit_parent }),
        "the close left Edit parent issue able to open the editor"
      ).toBeDisabled()
    );
    expect(document.activeElement, "the close moved the focus off the parent's link").toBe(link);
  } finally {
    stopBlurring();
    unmount();
    restore();
  }
});

// "a close made elsewhere leaves the focus on the blocked-by editor's Save while its save is
// out" goes with the row's editor too (11.2, "Where it sits": the sidebar draws the issues this
// one waits on as keys alone, with no editor).

// The pins are read for their words only where there is a pin, so an issue with none costs no
// request of the questions, comments and messages.
test("with no pin, Pinned reads None and sends no request", async () => {
  const { pinReads, restore } = stubIssueApi();
  const { unmount } = renderDetails();

  try {
    const pins = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
    expect(pins).toHaveTextContent(CONTROL_LABELS.none);
    expect(within(pins).queryAllByRole("link")).toHaveLength(0);
    // The panel's reads have gone out by the time the Repository row has read the project list.
    await waitFor(() => expect(api.listProjects).toHaveBeenCalled());
    // Pinned's read is of every ask ("all"); the sidebar sends no read of the open ones, since
    // its Review group reads the document's own approval (`IssueSidebarGroups`).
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

// Pinned said None before the reader's state had answered, so a reader with pins read for a
// moment that they had none. Until that state answers the section draws its heading alone, and
// once it answers with no pin it says None.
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

// The outline reads the questions, the comments and the messages under the keys Pinned reads
// them by, and keeps them fresh by events (`useIssueTree.ts`), so Pinned reads them with the same
// options: a window focus past the app's 30 s staleness reads none of them again. The reader's
// state keeps the app's defaults, so its second read shows the focus was handled.
test("with a pin, a window focus past 30 s reads none of Pinned's questions, comments and messages again", async () => {
  const { getMyState, pinReads, restore } = stubIssueApi();
  getMyState.mockResolvedValue(
    pinnedState(conversationItemId("comment", "4a7c2e19-8b3d-4f60-a1e5-6c9d0b2f3e47"))
  );
  const client = appClient();
  const { unmount } = renderDetails(undefined, undefined, client);

  try {
    // Pinned's read is of every ask ("all"); the sidebar sends no read of the open ones, since
    // its Review group reads the document's own approval (`IssueSidebarGroups`).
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

/** The reader's state with each conversation `id` (`conversationItemId`'s `<kind>:<id>`) of
 *  CORE-1 pinned, as `pins.ts` writes a pin into `dismissed`. */
function pinnedState(...ids: string[]): UserState {
  return {
    "CORE-1": { dismissed: ids.map(pinnedItemMarker), last_read_seq: 0, pinned: false, seq: 0 },
  };
}

/** A comment of CORE-1 as the comments read answers it, with the server's reading of its body
 *  where `tree` is given. */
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

/** A root message of CORE-1 as the messages read answers it, with what `more` sets over it: its
 *  author's corrections of it, where they made one. */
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

// Until the read that holds a pin's words answers, the pin is drawn by the page's word for its
// kind, never by the id it was pinned under; once it answers, by its first line.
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

// No read holds a handoff's words, so its pin is drawn by the page's word for it, and it opens
// the history, where the handoff is.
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

// A pin's line is its record's words as its row in the outline reads them, from the server's
// reading of the text, so the symbols that format the body are not drawn as text.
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

// R5 and R8 over a pin: its line is its record's one line as the outline draws a node's
// (`useNodeLine`), so a bare address in the record reads, once the page has named it, as plain
// text writes an issue reference - its key alone, with no status and no title - and never as the
// address. Drawn from the words of the record's reading alone, the line spelled the address out.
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

/** When the pinned posts below were edited, and when deleted. */
const PIN_EDITED_AT = "2026-09-09T01:00:00Z";
const PIN_DELETED_AT = "2026-09-09T02:00:00Z";

/** A session nobody named, which the page calls by its word for an agent and never by its id. */
const UNNAMED_SESSION: Actor = { id: "0f8e2c4a-1111-4222-8333-444455556666", kind: "session" };

/** Pinned's row of the pin `id` (`conversationItemId`'s `<kind>:<id>`, or `eventItemId`'s). */
function pinRow(id: string): HTMLElement {
  const row = document.querySelector(`[data-pin="${id}"]`);
  if (!(row instanceof HTMLElement)) throw new Error(`Pinned draws no row for ${id}`);
  return row;
}

/** The link of Pinned's row of the pinned conversation `id`, to what it pins. */
function pinLink(id: string): HTMLElement {
  return within(pinRow(id)).getByRole("link");
}

// R2 of dispatch://INFRA-1523: a pinned comment or message its author edited is drawn by its first
// line, then ` · edited`, inside its link, as a parent line in the outline says it
// (`node-line.tsx`'s `ParentLink`). The mark is the page's own word, marked as its chrome.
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

// R3 of dispatch://INFRA-1523, and INFRA-1196's decision 342: a pinned comment or message its
// author deleted is drawn as the deleted line, from the delete and never from its words, as its
// row in the outline draws it (`DeletedLine`), and stays a link to the post. Its actor is named as
// the page names an author: a session nobody named reads as the page's word for an agent, never
// by its id. The read and the cache both hold a deleted post's body empty; the words are kept
// here so the line is shown to come from the delete and never from them.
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

/** CORE-1's `comment.created` event `id`, of a comment its author edited at `editedAt` (null for
 *  one nobody edited), as the history's read answers it: the read stamps the post's own marks on
 *  the event (`attachPostMarks` in `api/events.go`). */
function commentCreated(
  id: number,
  body: string,
  editedAt: string | null
): Extract<DispatchEvent, { type: "comment.created" }> {
  // A person, typed as the event's actor union reads one (its kind a literal).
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

// R2 of dispatch://INFRA-1523: a pinned line of the history whose post its author edited since
// says ` · edited` after the line, as the margin's Pinned tab says it (`EventEditedMark`). The
// mark is the page's own word, marked as its chrome. A line whose post nobody edited says nothing
// of an edit. The history's read of the log leaves out every event that writes a post, so the
// two lines here are events its pages never hold: Pinned reads them by their ids, once the
// history's own log has answered holding neither.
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

// The sidebar's History group draws the three newest events (`HistoryNewest`) until "Show the
// history" draws the whole list, and only the whole list reads the history's log. While it is
// folded, Pinned reads each pinned line of the history by its id, so the line says who did what
// rather than standing as its History link alone.
test("a pinned history line says who did what while the History group is folded", async () => {
  await warmMarkdownRenderer();
  const pinned = commentCreated(21, "Hold the deploy.", null);
  const { getMyState, restore } = stubIssueApi();
  getMyState.mockResolvedValue(pinnedState(eventItemId(pinned)));
  const readByIds = spyOn(api, "getIssueEvents").mockImplementation(async (_key, options) =>
    options?.ids === undefined ? [] : [pinned]
  );
  const { queryClient, unmount } = renderDetails();

  try {
    await screen.findByRole("button", { name: CONTROL_LABELS.show_history });
    await waitFor(() => {
      const words = pinRow(eventItemId(pinned)).querySelector("[data-node-words]")?.textContent;
      expect(words, "the pinned line does not name who did it").toContain("alice");
      expect(words, "the pinned line does not say what was done").toContain("Hold the deploy.");
    });
    expect(screen.queryByTestId("issue-history"), "the History group is not folded").toBeNull();
    expect(
      queryClient.getQueryData(["events", "CORE-1", "history"]),
      "the history's log was read while the History group is folded"
    ).toBeUndefined();
    expect(readByIds, "Pinned did not read its pinned event by its id").toHaveBeenCalledWith(
      "CORE-1",
      { ids: "21" }
    );
  } finally {
    unmount();
    readByIds.mockRestore();
    restore();
  }
});

// An Unpin takes its pin's row away, so the focus goes on to the next pin's link, else the one
// before it, else the Pinned heading, rather than falling to the page.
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
  // Each unpin is held out, so the page shows its own state of the pins throughout.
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

// Pinned draws its first 20 pins. Unpin on the 20th, the last pin drawn, takes its row away,
// and the 21st pin, which no row drew, is drawn in its place: the focus goes to that pin's link,
// at the place of the row the Unpin took away, and not to the 19th pin before it. A choice made
// before the list is drawn again finds no pin after the 20th, and takes the one before.
test("Unpin of the last pin drawn gives the focus to the pin drawn in its place", async () => {
  const user = userEvent.setup();
  const { getMyState, pinReads, restore } = stubIssueApi();
  const ids = numbered("6d9f3a4b-8c5e-4fa0-9b2c-3d4e5f6a7b", PAGE_SIZE + 5);
  const words = (index: number) => `Pin ${String(index + 1).padStart(2, "0")}.`;
  getMyState.mockResolvedValue(pinnedState(...ids.map((id) => conversationItemId("comment", id))));
  pinReads.comments.mockResolvedValue(ids.map((id, index) => commentOf(id, words(index))));
  // The unpin is held out, so the page shows its own state of the pins throughout.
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

// The two comments of CORE-1 the table below pins, each drawn by its words.
const FIRST_PIN = "4b7d1e2f-6a3c-4d8e-9f0a-1b2c3d4e5f60";
const SECOND_PIN = "5c8e2f3a-7b4d-4e9f-8a1b-2c3d4e5f6a71";
const PIN_WORDS: Readonly<Record<string, string>> = {
  [FIRST_PIN]: "First pin.",
  [SECOND_PIN]: "Second pin.",
};

// A route to an agent's session, which the route's row draws inside the agent's name, and one to
// a role, which it draws as its address.
const SESSION_ROUTE = "session:7d9f3a4b-8c5e-4fa0-9b2c-3d4e5f6a7b82";
const ROLE_ROUTE = "role:legion-controller-core";

/** What Dispatch holds in a case of the table below: the issue (the fixture's where none is
 *  named), the comments the reader has pinned, and the issues that wait on CORE-1. */
interface Held {
  readonly issue?: IssueDetails;
  readonly pins?: readonly string[];
  readonly waiting?: readonly string[];
}

/** One case of the table below: what Dispatch holds before the change made elsewhere and what the
 *  change moves (`after`, over `before`), and the element the reader's focus is on as it lands,
 *  which the change takes off the page or disables. */
interface TakenAway {
  readonly after: Held;
  readonly before: Held;
  readonly focused: (user: UserEvent) => Promise<HTMLElement>;
}

/** The row of the sidebar named `name`, once the sidebar is drawn. Its label is plain words
 *  beside the value (`SidebarRow`), where the panel's was the page's chrome, so the row itself
 *  is what the case waits for. */
async function drawnRow(name: string): Promise<HTMLElement> {
  return waitFor(() => detailsRow(name));
}

/** The link to `issueKey` in the sidebar row `label` draws (`data-sidebar-issue`): the issue as
 *  one unit, named by its key, its status word once and its title; its mark is decorative. */
async function sidebarIssueLink(label: string, issueKey: string): Promise<HTMLElement> {
  const row = await drawnRow(label);
  const link = row.querySelector<HTMLElement>(`[data-sidebar-issue="${issueKey}"]`);
  if (link === null) throw new Error(`the ${label} row draws no ${issueKey} link`);
  return link;
}

/** The sidebar, the element the issue's groups are drawn in (the design's 11.2), where Details'
 *  panel drew them. */
function detailsPanel(): HTMLElement {
  const panel = document.querySelector(`[${ISSUE_SIDEBAR_ATTRIBUTE}]`);
  if (!(panel instanceof HTMLElement)) throw new Error("the page draws no sidebar");
  return panel;
}

/** The first pin's link, once Pinned has read its words. */
async function firstPinLink(): Promise<HTMLElement> {
  const section = await screen.findByRole("region", { name: CONTROL_LABELS.pinned });
  return within(section).findByRole("link", { name: PIN_WORDS[FIRST_PIN] });
}

/** The route's control, drawn inside the agent's name or on its own. */
function routeControl(): HTMLElement {
  return within(rowAt("route")).getByRole("button", { name: /^Messages default to / });
}

/**
 * The elements of Details below, each of which a change made elsewhere takes off the page, or
 * disables, while it holds the focus, and which one case can drive through the query cache: a
 * pin, a blocker, a reference, a file or a priority taken away, a route moved, a claim made,
 * released or taken again, a list's Show more as the list falls to the 20 entries it draws, a
 * value set for an entry of Add's open menu or for its only one, the repository's None and its
 * text drawn in each other's place, the priority's line moved by another session's write, and
 * the issue closed while the focus is on a control of Development. None of these is a press of
 * the reader's.
 */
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
      after: { issue: { ...issue, blocks: ["CORE-5"] } },
      before: {},
      focused: async () =>
        within(await drawnRow(PROPERTY_LABELS.blocks)).findByText(CONTROL_LABELS.none),
    },
  ],
  [
    "a waiting issue's link in Blocks, that issue no longer waiting",
    {
      after: { issue: { ...issue, blocks: ["CORE-6"] } },
      before: { issue: { ...issue, blocks: ["CORE-5", "CORE-6"] } },
      // Blocked by and Blocks draw each issue as one unit now - its status mark, its key, its
      // status word and its title (the design's 11.2). The data marker identifies the issue;
      // its accessible name reads its key, its status word once and its title.
      focused: async () => sidebarIssueLink(PROPERTY_LABELS.blocks, "CORE-5"),
    },
  ],
  // "Blocks' Show more, the issues that wait falling to 20" is gone with the row's pages: the
  // sidebar caps its lists with a "+N, show all" control instead (11.2, `CappedGroup`).
  [
    "Blocked by's link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: ["CORE-3"] } },
      before: { issue: { ...issue, blocked_by: ["CORE-2", "CORE-3"] } },
      focused: async () => sidebarIssueLink(PROPERTY_LABELS.blocked_by, "CORE-2"),
    },
  ],
  [
    "Blocked by's last link, that blocker taken away in another session",
    {
      after: { issue: { ...issue, blocked_by: [] } },
      before: { issue: { ...issue, blocked_by: ["CORE-2"] } },
      focused: async () => sidebarIssueLink(PROPERTY_LABELS.blocked_by, "CORE-2"),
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
        within(await drawnRow(PROPERTY_LABELS.parent)).findByRole("link", { name: /CORE-2/ }),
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
      focused: async () => within(await drawnRow(PROPERTY_LABELS.claim)).findByText("No one"),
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
          // The sidebar's control says in words what a tooltip would, so its name runs on past
          // the key with "so another agent can take the issue" (R6).
          name: /^Release the claim on CORE-1/,
        }),
    },
  ],
  // Removed with the panel: "the failed release's Retry, the claim taken again in another
  // session". The panel said a refused release in its own line, with a Retry that released
  // again (`IssueClaimControl.tsx`, deleted with the panel that drew it). The Claimed by row
  // holds "the agent, its live state, since when, and 'Release'" and no line (the design's
  // 11.2, People; 11.7: "R14 holds the properties in one Details panel that opens over the
  // page. Here they stand in a sidebar that is always shown"): a release Dispatch refuses
  // shows in the shell's pending-writes indicator, with every other write the sidebar does not
  // say at a row, as a refused save of the labels does (`IssueLabels.tsx`). The three fields
  // the design names - the parent, the route and the repository - keep their lines there
  // (root R22, the design's 11.6).
  [
    "a file's link, that file taken away",
    {
      after: { issue: withNotes(1) },
      before: { issue: withNotes(2) },
      focused: async () => {
        // The row draws its count as the control that opens its files (the design's 11.2,
        // Code; step 9's review, fix 29), so the link stands one press from it. Its name is
        // the row's label and the bare count (the triage's item 57: no brackets).
        const row = await drawnRow(PROPERTY_LABELS.files);
        if (within(row).queryByRole("link", { name: /^notes-02\.md/ }) === null) {
          const count = within(row).getByRole("button", {
            name: new RegExp(`^${PROPERTY_LABELS.files} \\d+$`),
          });
          // The press opens the list, which is a state change: inside `act`, so React's render
          // lands before the link is read and the row prints no act message.
          act(() => count.click());
        }
        return within(row).findByRole("link", { name: /^notes-02\.md/ });
      },
    },
  ],
  // "Files' Show more, the files falling to 20" is gone with the row's pages: the sidebar caps
  // its lists with a "+N, show all" control instead (11.2, `CappedGroup`).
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
        within(await drawnRow(PROPERTY_LABELS.advances)).findByRole("link", { name: "PRI-7" }),
    },
  ],
  // "the add control beside Add, the first priority added in another session" is gone with it,
  // and so is "the Advances row's picker trigger, the last priority taken away in another
  // session": the row always shows and keeps its one trigger, which only changes its name as
  // the set fills or empties, so no change elsewhere takes that control away (the design's
  // 11.2, "Every group shows even when a value is empty, as GitHub's does").
  // Add's own entries are gone with Add: the menu is drawn nowhere now that "Every group shows
  // even when a value is empty, as GitHub's does" (the design's 11.2) and "R14 holds the
  // properties in one Details panel that opens over the page. Here they stand in a sidebar that
  // is always shown" (11.7). Removed with it: "Add's menu entry, its property set in another
  // session"; "Add's bottom menu entry, its property set in another session while Add stays";
  // "Add's menu entry, with Add itself, its only property set in another session"; "Add's menu
  // entry, the issue closed in another session".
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
  // "Add, the issue closed in another session" goes with them: the control itself is drawn
  // nowhere (11.2, 11.7, above).
  [
    "Set parent issue, the issue closed in another session",
    {
      after: { issue: closedIssue },
      before: {},
      focused: () => screen.findByRole("button", { name: SET_PARENT_IN_ROW }),
    },
  ],
  // "Blocked by's control, the issue closed in another session" is gone with the row's editor:
  // the sidebar draws the issues this one waits on as keys alone (11.2, "Where it sits").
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

// A change the reader did not make - another session's write, the read it sets off, a close made
// elsewhere - takes away the element of Details that held the focus. Details keeps the rule of
// every page of Dispatch: the focus stays on the page's body, where the browser put it, and no
// element of Details takes it, then or two frames and a task later, as a keeper that waits would.
// Each change here comes through the query cache, as the reads of such a change land; a control a
// close disables drops its focus to the body as Chromium drops it (`emulateChromiumFocusFixup`).
test.each(TAKEN_AWAY)(
  "%s: the focus stays on the page's body, and no element of Details takes it",
  async (_name, { after, before, focused }) => {
    const user = userEvent.setup();
    const { getIssue, getMyState, pinReads, restore } = stubIssueApi();
    const reference = buildDispatchReference({ key: "CORE-1", kind: "issue" });
    const getReferences = spyOn(api, "getReferences");
    // The Advances row reads the priorities, to name the one the issue advances.
    const priorities = spyOn(api, "listPriorities").mockResolvedValue(noLivePriorities);
    pinReads.comments.mockResolvedValue(
      Object.entries(PIN_WORDS).map(([id, words]) => commentOf(id, words))
    );
    // Makes `held` what Dispatch answers and, once Details is drawn, what its reads hold.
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
    const { queryClient, unmount } = renderDetails(referencedByAtTheFoot, OPEN_DRAWER);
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
// A stale prior approval is no request, so it moves no approval control: the sidebar's Review
// group draws the gate's steps from the issue read, and the spec's step keeps its actions.
test("a stale approval moves no approval control", async () => {
  const { getIssue, restore } = stubIssueApi();
  const approval = {
    at: "2026-09-10T00:00:00Z",
    by: { id: "alice", kind: "user" as const },
    carries_version: null,
    latest_version: 3,
    state: "stale",
    version: 2,
  };
  getIssue.mockResolvedValue({
    ...issue,
    approval_gate: [
      { approval: null, artifact_id: null, step: "criteria" },
      { approval, artifact_id: specArtifact.id, step: "spec" },
    ],
    artifacts: [{ ...specArtifact, approval }],
  });
  const { queryClient, unmount } = renderDetails();
  const actions = () =>
    within(screen.getByTestId("issue-review")).queryAllByRole("button", {
      name: /^(Approve|Request changes)\b/,
    });
  try {
    // The issue's read draws the sidebar, whose Review group reads the gate and the spec's
    // approval from that read and draws its steps once what stands above it has landed; every
    // other read the sidebar started then settles.
    const steps = await screen.findByTestId("issue-approval-steps");
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(
      Array.from(steps.querySelectorAll("[data-approval-step]")).map((step) =>
        step.getAttribute("data-approval-step")
      )
    ).toEqual(["criteria", "spec"]);
    expect(within(steps).getByText("Not requested")).not.toBeNull();
    expect(api.listProjects).toHaveBeenCalledTimes(1);
    expect(actions().length, "the stale approval moved Review's controls").toBeGreaterThan(0);
  } finally {
    unmount();
    restore();
  }
});
