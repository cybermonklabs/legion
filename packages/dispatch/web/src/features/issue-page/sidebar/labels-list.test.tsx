import { afterEach, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../../__tests__/send-answers";
import { api } from "../../../api/client";
import { primarySpec } from "../../../api/issue-cache";
import { legionIssueQuery } from "../../../api/legion-issue";
import { issueQuery, userStateQuery } from "../../../api/queries";
import { DispatchQueryClient } from "../../../api/query-client";
import type { IssueDetails, UserState } from "../../../api/types";
import { PHONE_VIEWPORT_QUERY } from "../../../hooks/useDialog";
import configuredFalse from "../../dashboard/fixtures/legion-issue/configured-false.json";
import { labelsControlName } from "../../issue/IssueLabels";
import { stateForIssue } from "../../issue/pins";
import { MarginProvider } from "../../margin/margin-context";
import { issue as marginIssue } from "../../margin/margin-fixture";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { GROUP_LIST_PAGE, PHONE_GROUP_LIST_PAGE } from "../details-leaves";
import { emptyDetailsReads } from "../details-reads-fixture";
import { DETAILS_ROW_ATTRIBUTE } from "../details-rows";
import type { IssueField } from "../IssueFieldForms";
import { patchAnswer } from "../issue-fixtures";
import { DETAILS_ATTRIBUTE, type MarginDrawer, MarginSlotProvider } from "../margin-slot";
import { NoTooltips } from "../NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "../page-words";
import { FollowingReaderActsProvider } from "../reader-acts";
import { SHOW_MORE, showMoreName } from "../show-more-fixture";
import { useIssueHeaderWrites } from "../useIssueHeaderWrites";
import { IssuePropertyGroups } from "./IssuePropertyGroups";

const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

const OPEN_DRAWER: MarginDrawer = {
  closedByReader: () => false,
  open: true,
  setOpen: () => undefined,
  setPage: () => undefined,
};

const originalMatchMedia = window.matchMedia;

afterEach(() => {
  window.matchMedia = originalMatchMedia;
});

function onAPhone(): void {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: query === PHONE_VIEWPORT_QUERY,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
}

function labelled(count: number): IssueDetails {
  return {
    ...marginIssue,
    labels: Array.from(
      { length: count },
      (_, index) => `label-${String(index + 1).padStart(2, "0")}`
    ),
    last_seq: 250,
    status: "todo",
  };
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

function Details({ issue, state }: { issue: IssueDetails; state: UserState | undefined }) {
  const writes = useIssueHeaderWrites(issue, stateForIssue(state, issue.key));
  const [editingField, setEditingField] = useState<IssueField | null>(null);
  return (
    <aside {...{ [DETAILS_ATTRIBUTE]: "" }}>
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
    </aside>
  );
}

function renderLabels(details: IssueDetails) {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(details);
  const projectLabels = spyOn(api, "getProjectLabels").mockResolvedValue({ labels: [] });
  const reads = emptyDetailsReads();
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(details, input)
  );
  const queryClient = detailsQueryClient();
  queryClient.setQueryData(legionIssueQuery("CORE-1").queryKey, {
    ...configuredFalse,
    issue: "CORE-1",
    project: "CORE",
  });
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <QueryClientProvider client={queryClient}>
        <MarginProvider>
          <ReferenceNamesProvider>
            <MarginSlotProvider drawer={OPEN_DRAWER}>
              <FollowingReaderActsProvider>
                <NoTooltips>
                  <CachedIssue>
                    {(issue, state) => <Details issue={issue} state={state} />}
                  </CachedIssue>
                </NoTooltips>
              </FollowingReaderActsProvider>
            </MarginSlotProvider>
          </ReferenceNamesProvider>
        </MarginProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    patchIssue,
    restore: () => {
      view.unmount();
      getIssue.mockRestore();
      projectLabels.mockRestore();
      reads.restore();
      patchIssue.mockRestore();
    },
  };
}

function labelsRow(): HTMLElement {
  const found = document.querySelector(`[${DETAILS_ROW_ATTRIBUTE}="labels"]`);
  if (!(found instanceof HTMLElement)) throw new Error("Details draws no Labels row");
  return found;
}

function shownLabels(): string[] {
  return [...labelsRow().querySelectorAll('[data-list-part="labels"]')].map(
    (chip) => chip.textContent ?? ""
  );
}

test.each([
  ["", GROUP_LIST_PAGE, () => {}],
  [" on a phone", PHONE_GROUP_LIST_PAGE, onAPhone],
] as const)(
  "the Labels group%s shows its first page of labels, then Show more with the count left, and a press shows the rest with the focus on the first new label",
  async (_where, page, viewport) => {
    viewport();
    const user = userEvent.setup();
    const details = labelled(page + 2);
    const all = details.labels ?? [];
    const { restore } = renderLabels(details);
    try {
      await waitFor(() => expect(shownLabels().length).toBeGreaterThan(0));
      expect(shownLabels(), "the Labels group does not stop at its first page").toEqual(
        all.slice(0, page)
      );
      const more = within(labelsRow()).getByRole("button", { name: SHOW_MORE });
      expect(more.textContent, "Show more does not say how many labels are left").toBe(
        showMoreName(2)
      );

      await user.click(more);
      await waitFor(() =>
        expect(shownLabels(), "Show more did not show the rest of the labels").toEqual(all)
      );
      expect(
        within(labelsRow()).queryByRole("button", { name: SHOW_MORE }),
        "Show more stays with no label left to show"
      ).not.toBeInTheDocument();
      expect(document.activeElement?.textContent, "the focus is not on the first new label").toBe(
        all[page]
      );
    } finally {
      restore();
    }
  }
);

test("a label removed while the Labels group holds labels back saves every label it did not show", async () => {
  const user = userEvent.setup();
  const details = labelled(GROUP_LIST_PAGE + 2);
  const all = details.labels ?? [];
  const { patchIssue, restore } = renderLabels(details);
  try {
    await waitFor(() => expect(shownLabels()).toEqual(all.slice(0, GROUP_LIST_PAGE)));
    await user.click(
      within(labelsRow()).getByRole("button", {
        name: labelsControlName("CORE-1", {
          labels: all,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      })
    );
    await user.click(await screen.findByRole("option", { name: all[0] }));
    await user.keyboard("{Escape}");
    await waitFor(() =>
      expect(patchIssue, "the save dropped the labels the group held back").toHaveBeenCalledWith(
        "CORE-1",
        { labels: all.slice(1) },
        keyedAttempt
      )
    );
  } finally {
    restore();
  }
});
