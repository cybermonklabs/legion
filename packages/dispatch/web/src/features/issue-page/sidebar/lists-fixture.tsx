import { spyOn } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, waitFor } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { answerIssuePatches } from "../../../__tests__/send-answers";
import { ApiError, api } from "../../../api/client";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { IssueDetails, UserState } from "../../../api/types";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { stateForIssue } from "../../issue/pins";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue } from "../../margin/margin-fixture";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { emptyDetailsReads } from "../details-reads-fixture";
import type { IssueField } from "../IssueFieldForms";
import { patchAnswer } from "../issue-fixtures";
import { type MarginDrawer, MarginSlotProvider } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { FollowingReaderActsProvider } from "../reader-acts";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { IssuePropertyGroups } from "./IssuePropertyGroups";

export const issue: IssueDetails = { ...marginIssue, last_seq: 250, status: "todo" };

export const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

export const TITLES_NOT_LOADED = "Could not load the titles of these issues.";
export const TITLES_RETRY = "Retry loading the titles of these issues";

export function readFailure(): ApiError {
  return new ApiError(500, { code: "INTERNAL", error: "read failed" });
}

export function issueLinkName(key: string): RegExp {
  return new RegExp(`^${key}(?: |$)`, "u");
}

export function detailsQueryClient(): QueryClient {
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

export function renderDetails(queryClient = detailsQueryClient()) {
  const legion = legionIssueQuery("CORE-1").queryKey;
  if (queryClient.getQueryData(legion) === undefined) {
    queryClient.setQueryData(legion, { ...configuredFalse, issue: "CORE-1", project: "CORE" });
  }
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <MarginSlotProvider drawer={OPEN_DRAWER}>
              <FollowingReaderActsProvider>
                <NoTooltips>
                  <CachedIssue>
                    {(details, state) => <Details issue={details} state={state} />}
                  </CachedIssue>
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

export function stubIssueApi(details: IssueDetails = issue) {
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

export function detailsRow(name: string): HTMLElement {
  const row = document.querySelector(`[data-details-property="${CSS.escape(name)}"]`);
  if (!(row instanceof HTMLElement)) throw new Error(`Details draws no ${name} row`);
  return row;
}

export function drawnRow(name: string): Promise<HTMLElement> {
  return waitFor(() => detailsRow(name));
}

export function keysFrom2(count: number): string[] {
  return Array.from({ length: count }, (_, index) => `CORE-${index + 2}`);
}
