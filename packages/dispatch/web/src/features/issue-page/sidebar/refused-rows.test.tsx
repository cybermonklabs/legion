import { expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { pick } from "../../../__tests__/list-picks";
import { answerIssuePatches } from "../../../__tests__/send-answers";
import { ApiError, api } from "../../../api/client";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { Issue, IssueDetails, UserState } from "../../../api/types";
import { userPreferenceStorageKey } from "../../../hooks/userPreference";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { assigneeControlName } from "../../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../../issue/DueDateControl";
import { labelsControlName } from "../../issue/IssueLabels";
import { stateForIssue } from "../../issue/pins";
import { repoControlName, repoTextControlName } from "../../issue/RepoControl";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue } from "../../margin/margin-fixture";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { emptyDetailsReads } from "../details-reads-fixture";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow } from "../details-rows";
import type { IssueField } from "../IssueFieldForms";
import { patchAnswer } from "../issue-fixtures";
import {
  DETAILS_ATTRIBUTE,
  type MarginDrawer,
  type MarginDrawerCause,
  MarginSlotProvider,
} from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { PROPERTY_GROUP_NAMES, type PropertyGroupName } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { PROPERTY_LABELS } from "../property-labels";
import { FollowingReaderActsProvider } from "../reader-acts";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { IssuePropertyGroups } from "./IssuePropertyGroups";

const issue: IssueDetails = {
  ...marginIssue,
  assignee: "alice",
  labels: ["bug"],
  last_seq: 250,
  status: "todo",
};

const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

const ROLE_ROUTE = "role:legion-controller-core";

const FOLDS = userPreferenceStorageKey("alice", "issue.property-groups");

interface DrawerCall {
  readonly cause: MarginDrawerCause;
  readonly open: boolean;
}

function detailsQueryClient(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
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

function DrawerPanel({
  calls,
  issue: details,
  state,
}: {
  calls: DrawerCall[];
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
}

function renderDrawer(calls: DrawerCall[]) {
  const queryClient = detailsQueryClient();
  queryClient.setQueryData(legionIssueQuery("CORE-1").queryKey, {
    ...configuredFalse,
    issue: "CORE-1",
    project: "CORE",
  });
  return render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <FollowingReaderActsProvider>
              <NoTooltips>
                <CachedIssue>
                  {(details, state) => <DrawerPanel calls={calls} issue={details} state={state} />}
                </CachedIssue>
              </NoTooltips>
            </FollowingReaderActsProvider>
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

function stubIssueApi() {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const projectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const reads = emptyDetailsReads();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );
  return {
    patchIssue,
    restore: () => {
      getIssue.mockRestore();
      projectLabels.mockRestore();
      reads.restore();
      patchIssue.mockRestore();
      window.localStorage.removeItem(FOLDS);
    },
  };
}

function groupFold(group: PropertyGroupName): HTMLElement {
  return screen.getByRole("button", { name: PROPERTY_GROUP_NAMES[group] });
}

function rowAt(row: DetailsRow): HTMLElement {
  const found = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`Details draws no ${row} row`);
  return found;
}

function drawer(): Element | null {
  return document.querySelector(`aside[${DETAILS_ATTRIBUTE}]`);
}

const REFUSED_WRITES: readonly (readonly [
  DetailsRow,
  PropertyGroupName,
  (user: UserEvent) => Promise<void>,
])[] = [
  [
    "labels",
    "labels",
    async (user) => {
      await user.click(
        within(await waitFor(() => rowAt("labels"))).getByRole("button", {
          name: labelsControlName("CORE-1", {
            labels: ["bug"],
            saving: false,
            words: CONTROL_NAME_WORDS,
          }),
        })
      );
      await user.click(await screen.findByRole("option", { name: "bug" }));
      await user.keyboard("{Escape}");
    },
  ],
  [
    "assignee",
    "people",
    async (user) => {
      await waitFor(() => rowAt("assignee"));
      await pick(user, assigneeControlName("CORE-1"), "Unassigned");
    },
  ],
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
      await user.click(
        await screen.findByRole("button", {
          name: dueDateTextControlName("CORE-1", { dueDate: null, words: CONTROL_NAME_WORDS }),
        })
      );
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
];

function refused(): ApiError {
  return new ApiError(400, { code: "INVALID_ISSUE", error: "refused" });
}

test.each(REFUSED_WRITES)(
  "a refused %s write that lands while Details is shut opens Details at its row",
  async (row, _group, start) => {
    const user = userEvent.setup();
    const { patchIssue, restore } = stubIssueApi();
    const held = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => held.promise);
    const calls: DrawerCall[] = [];
    const { unmount } = renderDrawer(calls);
    try {
      await start(user);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      await user.click(screen.getByRole("button", { name: "Close Details" }));
      expect(drawer(), "the reader's close left Details open").toHaveAttribute("hidden");

      await act(async () => held.reject(refused()));
      await waitFor(() =>
        expect(
          calls.filter(({ cause }) => cause === "refusal"),
          "the refusal did not open Details"
        ).toEqual([{ cause: "refusal", open: true }])
      );
      expect(drawer(), "Details is still shut after the refusal").not.toHaveAttribute("hidden");
      expect(rowAt(row), "the refused write's row is not in sight").toBeVisible();
    } finally {
      unmount();
      restore();
    }
  }
);

test.each(REFUSED_WRITES)(
  "a refused %s write that lands while Details is open and its group folded unfolds the group",
  async (row, group, start) => {
    const user = userEvent.setup();
    const { patchIssue, restore } = stubIssueApi();
    const held = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => held.promise);
    const calls: DrawerCall[] = [];
    const { unmount } = renderDrawer(calls);
    try {
      await start(user);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      await user.click(groupFold(group));
      expect(groupFold(group), "the reader's fold left the group open").toHaveAttribute(
        "aria-expanded",
        "false"
      );

      await act(async () => held.reject(refused()));
      await waitFor(() =>
        expect(groupFold(group), "the refusal left the row's group folded").toHaveAttribute(
          "aria-expanded",
          "true"
        )
      );
      expect(drawer(), "the refusal shut Details").not.toHaveAttribute("hidden");
      expect(rowAt(row), "the refused write's row is not in sight").toBeVisible();
    } finally {
      unmount();
      restore();
    }
  }
);

test("a refused assignee says Dispatch's reason in its row once Details opens at it", async () => {
  const user = userEvent.setup();
  const { patchIssue, restore } = stubIssueApi();
  const held = Promise.withResolvers<Issue>();
  patchIssue.mockImplementationOnce(() => held.promise);
  const calls: DrawerCall[] = [];
  const { unmount } = renderDrawer(calls);
  try {
    await waitFor(() => rowAt("assignee"));
    await pick(user, assigneeControlName("CORE-1"), "Unassigned");
    await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
    await user.click(groupFold("people"));
    await user.click(screen.getByRole("button", { name: "Close Details" }));

    await act(async () =>
      held.reject(
        new ApiError(400, {
          code: "ASSIGNEE_NOT_ALLOWED",
          error: '"bob" has not signed in to Dispatch',
        })
      )
    );
    const alert = await waitFor(() => within(rowAt("assignee")).getByRole("alert"));
    await waitFor(() =>
      expect(
        alert,
        "the Assignee row's refusal is drawn where the reader cannot see it"
      ).toBeVisible()
    );
    expect(alert).toHaveTextContent('"bob" has not signed in to Dispatch');
  } finally {
    unmount();
    restore();
  }
});
