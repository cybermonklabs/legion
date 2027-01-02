import { expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { prioritiesAnswer } from "../../../__tests__/priorities-answer";
import { answerIssuePatches } from "../../../__tests__/send-answers";
import { ApiError, api } from "../../../api/client";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { Issue, IssueDetails, UserState } from "../../../api/types";
import { userPreferenceStorageKey } from "../../../hooks/userPreference";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { stateForIssue } from "../../issue/pins";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue } from "../../margin/margin-fixture";
import { addPriorityControlName } from "../../priorities/IssuePriorityLine";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { SendStoppedError } from "../../writes/keyed-write";
import { blockedByControlName } from "../details-names";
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
import { PROPERTY_GROUP_NAMES } from "../page-structure";
import { CONTROL_LABELS } from "../page-words";
import { FollowingReaderActsProvider } from "../reader-acts";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { IssuePropertyGroups } from "./IssuePropertyGroups";

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

const FOLDS = userPreferenceStorageKey("alice", "issue.property-groups");

const ONE_LIVE_PRIORITY = prioritiesAnswer(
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

interface DrawerCall {
  readonly cause: MarginDrawerCause;
  readonly open: boolean;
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
  const queryClient: QueryClient = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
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
  const reads = emptyDetailsReads();
  const stubs = [
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] }),
    spyOn(api, "listPriorities").mockResolvedValue(ONE_LIVE_PRIORITY),
  ];
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );
  return {
    patchIssue,
    restore: () => {
      for (const stub of stubs) stub.mockRestore();
      reads.restore();
      patchIssue.mockRestore();
      window.localStorage.removeItem(FOLDS);
    },
  };
}

function whereFold(): HTMLElement {
  return screen.getByRole("button", { name: PROPERTY_GROUP_NAMES.where });
}

function rowAt(row: DetailsRow): HTMLElement {
  const found = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="${row}"]`);
  if (!(found instanceof HTMLElement)) throw new Error(`Details draws no ${row} row`);
  return found;
}

function drawer(): Element | null {
  return document.querySelector(`aside[${DETAILS_ATTRIBUTE}]`);
}

const FAILED_WRITES: readonly (readonly [DetailsRow, (user: UserEvent) => Promise<void>])[] = [
  [
    "blocked-by",
    async (user) => {
      await user.click(
        await screen.findByRole("button", { name: blockedByControlName("CORE-1", 0) })
      );
      await user.click(await screen.findByLabelText("Issues CORE-1 waits on"));
      await user.paste("CORE-9");
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }));
    },
  ],
  [
    "advances",
    async (user) => {
      await user.click(
        await screen.findByRole("button", { name: addPriorityControlName("CORE-1") })
      );
      const listbox = await screen.findByRole("listbox", { name: "Priorities options" });
      await user.click(
        await within(listbox).findByRole("option", { name: /Evals collecting data now$/u })
      );
      await user.keyboard("{Escape}");
    },
  ],
];

const ENDINGS: readonly (readonly [string, () => Error])[] = [
  ["refused", () => new ApiError(400, { code: "INVALID_ISSUE", error: "refused" })],
  ["stopped without an answer", () => new SendStoppedError()],
];

const FAILURES = FAILED_WRITES.flatMap(([row, start]) =>
  ENDINGS.map(([ending, failure]) => [row, ending, start, failure] as const)
);

test.each(FAILURES)(
  "a %s write %s while Details is shut opens Details at its row",
  async (row, _ending, start, failure) => {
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

      await act(async () => held.reject(failure()));
      await waitFor(() =>
        expect(
          calls.filter(({ cause }) => cause === "refusal"),
          "the failed write did not open Details"
        ).toEqual([{ cause: "refusal", open: true }])
      );
      expect(drawer(), "Details is still shut after the failed write").not.toHaveAttribute(
        "hidden"
      );
      expect(rowAt(row), "the failed write's row is not in sight").toBeVisible();
      expect(
        within(rowAt(row)).getByRole("alert"),
        "the row does not say how its write ended"
      ).toBeVisible();
    } finally {
      unmount();
      restore();
    }
  }
);

test.each(FAILURES)(
  "a %s write %s while Details is open and Where it sits folded unfolds the group",
  async (row, _ending, start, failure) => {
    const user = userEvent.setup();
    const { patchIssue, restore } = stubIssueApi();
    const held = Promise.withResolvers<Issue>();
    patchIssue.mockImplementationOnce(() => held.promise);
    const calls: DrawerCall[] = [];
    const { unmount } = renderDrawer(calls);
    try {
      await start(user);
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      await user.click(whereFold());
      expect(whereFold(), "the reader's fold left Where it sits open").toHaveAttribute(
        "aria-expanded",
        "false"
      );

      await act(async () => held.reject(failure()));
      await waitFor(() =>
        expect(whereFold(), "the failed write left Where it sits folded").toHaveAttribute(
          "aria-expanded",
          "true"
        )
      );
      expect(drawer(), "the failed write shut Details").not.toHaveAttribute("hidden");
      expect(rowAt(row), "the failed write's row is not in sight").toBeVisible();
      expect(
        within(rowAt(row)).getByRole("alert"),
        "the row does not say how its write ended"
      ).toBeVisible();
    } finally {
      unmount();
      restore();
    }
  }
);
