import { expect, jest, type Mock, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock, tick } from "../../../__tests__/fake-clock";
import { api } from "../../../api/client";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { IssueDetails, ReferenceTargets, UserState } from "../../../api/types";
import { userPreferenceStorageKey } from "../../../hooks/userPreference";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { stateForIssue } from "../../issue/pins";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue, specArtifact } from "../../margin/margin-fixture";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { emptyDetailsReads } from "../details-reads-fixture";
import type { IssueField } from "../IssueFieldForms";
import { type MarginDrawer, MarginSlotProvider } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { PROPERTY_GROUP_NAMES, type PropertyGroupName } from "../page-structure";
import { ANSWER_LINES } from "../page-words";
import { FollowingReaderActsProvider } from "../reader-acts";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { groupId } from "./group-parts";
import { IssuePropertyGroups } from "./IssuePropertyGroups";

const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

const FOLDS = userPreferenceStorageKey("alice", "issue.property-groups");

const REVIEW_LIMIT_MS = 2_500;

function renderDetails(queryClient: QueryClient = detailsQueryClient()) {
  const legion = legionIssueQuery("CORE-1").queryKey;
  queryClient.setQueryData(legion, { ...configuredFalse, issue: "CORE-1", project: "CORE" });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <MarginSlotProvider drawer={OPEN_DRAWER}>
              <FollowingReaderActsProvider>
                <NoTooltips>
                  <CachedIssue />
                </NoTooltips>
              </FollowingReaderActsProvider>
            </MarginSlotProvider>
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return { queryClient, unmount: view.unmount };
}

function detailsQueryClient(): QueryClient {
  return new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: Infinity } },
  });
}

function CachedIssue(): ReactNode {
  const details = useQuery(issueQuery("CORE-1")).data;
  const state = useQuery(userStateQuery()).data;
  return details === undefined ? null : <Details issue={details} state={state} />;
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

function stubIssueApi(details: IssueDetails): {
  readonly getIssue: Mock<typeof api.getIssue>;
  readonly restore: () => void;
  readonly titles: Mock<typeof api.getReferenceTargets>;
} {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const reads = emptyDetailsReads();
  const titles = spyOn(api, "getReferenceTargets").mockImplementation(
    () => Promise.withResolvers<ReferenceTargets>().promise
  );
  return {
    getIssue,
    restore: () => {
      titles.mockRestore();
      getIssue.mockRestore();
      reads.restore();
    },
    titles,
  };
}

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

const UNRELATED = gatedReview({ blocked_by: [], blocks: [], needs: [], parent: null });

const BLOCKED = gatedReview({
  blocked_by: ["CORE-3"],
  blocks: [],
  needs: ["CORE-3"],
  parent: null,
});

const REVIEW_ACTION = /^(Approve|Request changes)\b/;

function groupFold(group: PropertyGroupName): HTMLElement {
  return screen.getByRole("button", { name: PROPERTY_GROUP_NAMES[group] });
}

function reviewDrawn(): { loading: boolean; reachable: number; steps: boolean } {
  const group = document.getElementById(groupId("review"));
  const line = group === null ? null : within(group).queryByText(ANSWER_LINES.loading_review);
  return {
    loading: line?.getAttribute("role") === "status",
    reachable: screen.queryAllByRole("button", { name: REVIEW_ACTION }).length,
    steps: screen.queryByTestId("issue-details-approval-steps") !== null,
  };
}

async function reachableApprove(): Promise<HTMLElement> {
  const approve = await screen.findByRole("button", { name: /^Approve\b/ });
  expect(approve.closest("[inert]"), "Approve is drawn inert").toBeNull();
  return approve;
}

test("while the titles read hangs, a loading line stands in Review's place with no approval behind it, and 2.5 s after the read started Approve and Request changes are drawn and reachable", async () => {
  jest.useFakeTimers();
  const { restore, titles } = stubIssueApi(BLOCKED);
  const { unmount } = renderDetails();

  try {
    for (let waited = 0; titles.mock.calls.length === 0 && waited < 2_000; waited += 10) {
      await tick(10, 10);
    }
    expect(titles, "Where it sits read no titles").toHaveBeenCalledTimes(1);
    expect(
      reviewDrawn(),
      "Review's place holds no loading line, or holds an approval, while the titles are out"
    ).toEqual({ loading: true, reachable: 0, steps: false });

    await tick(2_000, 10);
    expect(reviewDrawn(), "Review drew its approval 2 s after the titles read started").toEqual({
      loading: true,
      reachable: 0,
      steps: false,
    });

    await tick(REVIEW_LIMIT_MS - 2_000, 10);
    expect(
      reviewDrawn(),
      "Review was not drawn 2.5 s after the titles read started, with that read still out"
    ).toEqual({ loading: false, reachable: 2, steps: true });
    expect(
      screen.getByTestId("issue-details-approval-steps").closest("[inert], [aria-hidden='true']"),
      "Review's approval is drawn inert or hidden"
    ).toBeNull();
  } finally {
    realClock();
    unmount();
    restore();
  }
});

interface AfterReviewDrawn {
  readonly drawn: IssueDetails;
  readonly folded?: PropertyGroupName;
  readonly start: (client: QueryClient, getIssue: Mock<typeof api.getIssue>) => void;
}

const AFTER_REVIEW_DRAWN: readonly (readonly [string, AfterReviewDrawn])[] = [
  [
    "Where it sits unfolds",
    { drawn: BLOCKED, folded: "where", start: () => act(() => groupFold("where").click()) },
  ],
  [
    "a live update adds the first relation",
    {
      drawn: UNRELATED,
      start: (client, getIssue) => {
        getIssue.mockResolvedValue(BLOCKED);
        act(() => {
          client.setQueryData(issueQuery("CORE-1").queryKey, BLOCKED);
        });
      },
    },
  ],
];

async function settleReads(): Promise<void> {
  await act(async () => {
    const { promise, resolve } = Promise.withResolvers<void>();
    setTimeout(resolve, 50);
    await promise;
  });
}

test.each(AFTER_REVIEW_DRAWN)(
  "once Review is drawn, %s with the titles read out, and Approve stays drawn, reachable and focused",
  async (cause, { drawn, folded, start }) => {
    if (folded !== undefined) window.localStorage.setItem(FOLDS, folded);
    const { getIssue, restore, titles } = stubIssueApi(drawn);
    const { queryClient, unmount } = renderDetails();

    try {
      const approve = await reachableApprove();
      expect(titles, "the titles were read before the cause").not.toHaveBeenCalled();
      act(() => approve.focus());
      expect(document.activeElement).toBe(approve);

      start(queryClient, getIssue);
      await waitFor(() =>
        expect(titles, `the titles were not read once ${cause}`).toHaveBeenCalledTimes(1)
      );
      await settleReads();

      expect(reviewDrawn(), `Review went or was held once ${cause}`).toEqual({
        loading: false,
        reachable: 2,
        steps: true,
      });
      expect(approve.closest("[inert]"), `Approve turned inert once ${cause}`).toBeNull();
      expect(document.activeElement, `the focus left Approve once ${cause}`).toBe(approve);
    } finally {
      unmount();
      restore();
      window.localStorage.removeItem(FOLDS);
    }
  }
);

test("an issue with no document and no gate draws no Review group and no empty place for it, and one with a document draws Review", async () => {
  const bare: IssueDetails = {
    ...issue,
    approval_gate: [],
    artifacts: [],
    primary_artifact_id: "",
  };
  const { getIssue, restore } = stubIssueApi(bare);
  const { queryClient, unmount } = renderDetails();

  try {
    await screen.findByRole("button", { name: PROPERTY_GROUP_NAMES.people });
    const groups = screen.getByTestId("issue-property-groups");
    expect(
      screen.queryByRole("button", { name: PROPERTY_GROUP_NAMES.review }),
      "Details draws a bare Review heading"
    ).toBeNull();
    expect(document.getElementById(groupId("review"))).toBeNull();
    expect(
      [...groups.children].filter((child) => child.childNodes.length === 0).length,
      "Details keeps an empty bordered place where Review would stand"
    ).toBe(0);

    getIssue.mockResolvedValue(issue);
    act(() => {
      queryClient.setQueryData(issueQuery("CORE-1").queryKey, issue);
    });
    expect(
      await screen.findByRole("button", { name: PROPERTY_GROUP_NAMES.review }),
      "an issue with a document draws no Review heading"
    ).toBeTruthy();
  } finally {
    unmount();
    restore();
  }
});
