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
import type { ArchitectureSource, Issue, IssueDetails, UserState } from "../../../api/types";
import { userPreferenceStorageKey } from "../../../hooks/userPreference";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { assigneeControlName } from "../../issue/AssigneeControl";
import { dueDateControlName, dueDateTextControlName } from "../../issue/DueDateControl";
import { componentsControlName } from "../../issue/IssueComponentsLine";
import { labelsControlName } from "../../issue/IssueLabels";
import { stateForIssue } from "../../issue/pins";
import { repoControlName, repoTextControlName } from "../../issue/RepoControl";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue } from "../../margin/margin-fixture";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { emptyDetailsReads } from "../details-reads-fixture";
import { DETAILS_ROW_ATTRIBUTE, type DetailsRow } from "../details-rows";
import type { IssueField } from "../IssueFieldForms";
import { narrowIssue, patchAnswer, sessionClaim } from "../issue-fixtures";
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
import { architecture } from "../shared-controls-fixture";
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

function stubIssueApi(details: IssueDetails = issue) {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const projectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const reads = emptyDetailsReads();
  const sources = spyOn(api, "listProjectArchitectureSources").mockResolvedValue([
    architectureSource,
  ]);
  const tree = spyOn(api, "getArchitecture").mockResolvedValue(architecture);
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(details, input)
  );
  const release = spyOn(api, "releaseIssueClaim").mockResolvedValue(
    narrowIssue({ ...details, claim: null })
  );
  return {
    hold: (held: Promise<Issue>) => {
      patchIssue.mockImplementationOnce(() => held);
      release.mockImplementationOnce(() => held);
    },
    sent: () => patchIssue.mock.calls.length + release.mock.calls.length,
    restore: () => {
      release.mockRestore();
      patchIssue.mockRestore();
      tree.mockRestore();
      sources.mockRestore();
      reads.restore();
      projectLabels.mockRestore();
      getIssue.mockRestore();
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

interface RefusedWrite {
  readonly details?: IssueDetails;
  readonly group: PropertyGroupName;
  readonly saysWhy: boolean;
  readonly start: (user: UserEvent) => Promise<void>;
}

const REFUSED_WRITES: readonly (readonly [DetailsRow, RefusedWrite])[] = [
  [
    "labels",
    {
      group: "labels",
      saysWhy: false,
      start: async (user) => {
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
    },
  ],
  [
    "assignee",
    {
      group: "people",
      saysWhy: true,
      start: async (user) => {
        await waitFor(() => rowAt("assignee"));
        await pick(user, assigneeControlName("CORE-1"), "Unassigned");
      },
    },
  ],
  [
    "claim",
    {
      details: { ...issue, claim: sessionClaim },
      group: "people",
      saysWhy: true,
      start: async (user) => {
        await user.click(
          await screen.findByRole("button", { name: "Release the claim on CORE-1" })
        );
      },
    },
  ],
  [
    "route",
    {
      group: "people",
      saysWhy: true,
      start: async (user) => {
        await user.click(
          await screen.findByRole("button", { name: "Messages default to no route" })
        );
        await user.click(await screen.findByLabelText(PROPERTY_LABELS.route));
        await user.paste(ROLE_ROUTE);
        await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_route }));
      },
    },
  ],
  [
    "parent",
    {
      group: "where",
      saysWhy: true,
      start: async (user) => {
        await user.click(
          within(await waitFor(() => rowAt("parent"))).getByRole("button", {
            name: CONTROL_LABELS.set_parent,
          })
        );
        await user.click(await screen.findByLabelText(PROPERTY_LABELS.parent));
        await user.paste("CORE-9");
        await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_parent }));
      },
    },
  ],
  [
    "due-date",
    {
      group: "where",
      saysWhy: true,
      start: async (user) => {
        await user.click(
          await screen.findByRole("button", {
            name: dueDateTextControlName("CORE-1", { dueDate: null, words: CONTROL_NAME_WORDS }),
          })
        );
        await user.click(await screen.findByLabelText(dueDateControlName("CORE-1")));
        await user.paste("2026-12-10");
        await user.keyboard("{Enter}");
      },
    },
  ],
  [
    "repository",
    {
      group: "code",
      saysWhy: true,
      start: async (user) => {
        await user.click(
          await screen.findByRole("button", {
            name: repoTextControlName("CORE-1", {
              resolvedRepo: null,
              words: CONTROL_NAME_WORDS,
            }),
          })
        );
        await user.click(await screen.findByRole("combobox", { name: repoControlName("CORE-1") }));
        await user.paste("acme/web");
        await user.keyboard("{Enter}");
      },
    },
  ],
  [
    "components",
    {
      group: "code",
      saysWhy: true,
      start: async (user) => {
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
        screen.getByRole("combobox", { name: "Search components" }).focus();
        await user.keyboard("{Escape}");
      },
    },
  ],
];

function refused(): ApiError {
  return new ApiError(400, { code: "INVALID_ISSUE", error: "refused" });
}

function expectWhyInRow(row: DetailsRow, { saysWhy }: RefusedWrite): void {
  if (!saysWhy) return;
  const alert = within(rowAt(row)).getByRole("alert");
  expect(alert, "the row does not say Dispatch's reason").toHaveTextContent("refused");
  expect(alert, "the row's reason is not in sight").toBeVisible();
}

test.each(REFUSED_WRITES)(
  "a refused %s write that lands while Details is shut opens Details at its row",
  async (row, write) => {
    const user = userEvent.setup();
    const { hold, restore, sent } = stubIssueApi(write.details);
    const held = Promise.withResolvers<Issue>();
    hold(held.promise);
    const calls: DrawerCall[] = [];
    const { unmount } = renderDrawer(calls);
    try {
      await write.start(user);
      await waitFor(() => expect(sent()).toBe(1));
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
      expectWhyInRow(row, write);
    } finally {
      unmount();
      restore();
    }
  }
);

test.each(REFUSED_WRITES)(
  "a refused %s write that lands while Details is open and its group folded unfolds the group",
  async (row, write) => {
    const user = userEvent.setup();
    const { hold, restore, sent } = stubIssueApi(write.details);
    const held = Promise.withResolvers<Issue>();
    hold(held.promise);
    const calls: DrawerCall[] = [];
    const { unmount } = renderDrawer(calls);
    try {
      await write.start(user);
      await waitFor(() => expect(sent()).toBe(1));
      await user.click(groupFold(write.group));
      expect(groupFold(write.group), "the reader's fold left the group open").toHaveAttribute(
        "aria-expanded",
        "false"
      );

      await act(async () => held.reject(refused()));
      await waitFor(() =>
        expect(groupFold(write.group), "the refusal left the row's group folded").toHaveAttribute(
          "aria-expanded",
          "true"
        )
      );
      expect(drawer(), "the refusal shut Details").not.toHaveAttribute("hidden");
      expect(rowAt(row), "the refused write's row is not in sight").toBeVisible();
      expectWhyInRow(row, write);
    } finally {
      unmount();
      restore();
    }
  }
);

test("a refused assignee says Dispatch's reason in its row once Details opens at it", async () => {
  const user = userEvent.setup();
  const { hold, restore, sent } = stubIssueApi();
  const held = Promise.withResolvers<Issue>();
  hold(held.promise);
  const calls: DrawerCall[] = [];
  const { unmount } = renderDrawer(calls);
  try {
    await waitFor(() => rowAt("assignee"));
    await pick(user, assigneeControlName("CORE-1"), "Unassigned");
    await waitFor(() => expect(sent()).toBe(1));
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
