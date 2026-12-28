import { beforeAll, expect, spyOn, test } from "bun:test";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useEffect } from "react";
import { MemoryRouter } from "react-router-dom";

import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { focusedName } from "../../__tests__/held-press";
import { signedInHolding } from "../../__tests__/issue-picks";
import { expectKept, noAnswer } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { pickNamed } from "../../__tests__/list-picks";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { IssueDetails } from "../../api/types";
import { Margin } from "../margin/Margin";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { emulateChromiumFocusFixup } from "./chromium-focus-fixup";
import { issueDetails } from "./decisions-filter/decisions-fixtures";
import { blockedByControlName } from "./details-names";
import { IssueOutlinePage } from "./IssueOutlinePage";
import { MarginSlotProvider, useMarginDrawerState } from "./margin-slot";
import { AppProviders, stubReads, stubViewRowReads } from "./slots/stage-fixtures";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = { ...issueDetails(), artifacts: [], title: "Hang the lanterns" };

function BesideDetails({ children }: { readonly children: ReactNode }): ReactNode {
  const drawer = useMarginDrawerState("CORE-1");
  const { setOpen } = drawer;
  useEffect(() => setOpen(true, "reader"), [setOpen]);
  return (
    <MarginSlotProvider drawer={drawer} drawsSlot>
      {children}
      <Margin />
    </MarginSlotProvider>
  );
}

function openOutlinePage({ details = false, of = issue } = {}) {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(of);
  const restoreReads = stubViewRowReads([
    ...stubReads(),
    getIssue,
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    spyOn(api, "getMyState").mockResolvedValue({}),
    spyOn(api, "getInbox").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: "CORE-1", kind: "issue" }),
    }),
  ]);
  const queryClient = signedInHolding();
  const page = (
    <main>
      <IssueOutlinePage />
    </main>
  );
  const view = render(
    <MemoryRouter initialEntries={["/issues/CORE-1"]}>
      <AppProviders client={queryClient}>
        {details ? <BesideDetails>{page}</BesideDetails> : page}
      </AppProviders>
    </MemoryRouter>
  );
  return {
    getIssue,
    queryClient,
    restore: () => {
      view.unmount();
      queryClient.clear();
      restoreReads();
    },
  };
}

test("Priority keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<IssueDetails>();
  const patchIssue = answerIssuePatches().mockReturnValue(answer.promise);
  const page = openOutlinePage();
  try {
    const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
    page.getIssue.mockRejectedValue(noAnswer());
    act(() => priority.focus());
    await user.keyboard("{Enter}");
    await user.keyboard("P1{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { priority: 1 }, keyedAttempt)
    );
    await act(async () => answer.resolve({ ...issue, priority: 1, resolved_priority: 1 }));
    await screen.findByText("Could not refresh this issue. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("this issue", priority, "Priority");
    expect(priority).toHaveAccessibleName("Priority of CORE-1 P1");
  } finally {
    page.restore();
    stopFocusFixup();
    patchIssue.mockRestore();
  }
});

test.each([404, 403])(
  "Priority hands the focus to the error's Back to inbox when Dispatch answers the read after it with %i",
  async (status) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage();
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      page.getIssue.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      return { ...issue, priority: 1, resolved_priority: 1 };
    });
    try {
      const priority = await screen.findByRole("button", { name: pickNamed("Priority of CORE-1") });
      act(() => priority.focus());
      await user.keyboard("{Enter}");
      await user.keyboard("P1{Enter}");
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(priority).not.toBeInTheDocument();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
    }
  }
);

const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
const ANSWERED_FROM_THE_REPLY: ReadonlySet<string> = new Set([
  "Issue title",
  "Messages go to",
  "Parent",
  "Issues CORE-1 waits on",
]);
const DATED = "2027-03-04";
const CLEAR_DATE = "Clear the due date of CORE-1";
const CLEAR_REPOSITORY = "Clear the repository of CORE-1";

test.each([
  ["Issue title", "Edit title", "Hang more lanterns", 404, {}],
  ["Issues CORE-1 waits on", blockedByControlName("CORE-1", 0), "CORE-9", 403, {}],
  ["Messages go to", "Messages default to no route", "role:reviewer", 404, {}],
  ["Parent", "Set parent issue", "CORE-9", 403, {}],
  ["Due date of CORE-1", "None, Due date of CORE-1", DATED, 403, {}],
  ["Repository of CORE-1", "None, Repository of CORE-1", "acme/gadgets", 404, {}],
  ["Due date of CORE-1", `${DATED}, Due date of CORE-1`, CLEAR_DATE, 404, { due_date: DATED }],
  [
    "Repository of CORE-1",
    "acme/gadgets, Repository of CORE-1",
    CLEAR_REPOSITORY,
    403,
    { repo: "acme/gadgets", resolved_repo: "acme/gadgets" },
  ],
] as const)(
  "%s, opened from %s, then %s, hands the focus to the error's Back to inbox when Dispatch answers the read after it with %i",
  async (field, opener, pressed, status, stored) => {
    const user = userEvent.setup();
    const stopFocusFixup = emulateChromiumFocusFixup();
    const page = openOutlinePage({ details: true, of: { ...issue, ...stored } });
    const patchIssue = answerIssuePatches().mockImplementation(async () => {
      page.getIssue.mockRejectedValue(new ApiError(status, { error: "not yours" }));
      if (ANSWERED_FROM_THE_REPLY.has(field)) throw savedBefore;
      return issue;
    });
    try {
      const text = await screen.findByRole("button", { name: opener });
      act(() => text.focus());
      await user.keyboard("{Enter}");
      const box = screen.getByLabelText(field);
      expect(focusedName(box, field)).toBe(field);
      if (pressed.startsWith("Clear")) {
        act(() => screen.getByRole("button", { name: pressed }).focus());
        await user.keyboard("{Enter}");
      } else {
        await user.keyboard(`${pressed}{Enter}`);
      }
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      const landing = await screen.findByRole("link", { name: "Back to inbox" });
      await afterFrameAndTasks();
      expect(focusedName(landing, "Back to inbox")).toBe("Back to inbox");
    } finally {
      page.restore();
      stopFocusFixup();
      patchIssue.mockRestore();
    }
  }
);

test("a refused read takes the issue's name off the tab until a read succeeds, and a read with no answer keeps it", async () => {
  const page = openOutlinePage();
  const readAgain = () =>
    act(() => page.queryClient.refetchQueries({ queryKey: issueQuery("CORE-1", true).queryKey }));
  try {
    await waitFor(() => expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch"));

    page.getIssue.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("Dispatch");

    page.getIssue.mockResolvedValue(issue);
    await readAgain();
    expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch");

    page.getIssue.mockRejectedValue(noAnswer());
    await readAgain();
    expect(document.title).toBe("CORE-1 · Hang the lanterns · Dispatch");
  } finally {
    page.restore();
  }
});

test("the page goes when Dispatch refuses the issue's short read after its own got no answer, and comes back when its own succeeds", async () => {
  const page = openOutlinePage();
  const { queryClient } = page;
  const drawn = () => screen.queryByRole("heading", { name: "Hang the lanterns" }) !== null;
  const readOwn = () =>
    act(() => queryClient.refetchQueries({ queryKey: issueQuery("CORE-1", true).queryKey }));
  try {
    await waitFor(() => expect(drawn()).toBe(true));
    await act(() => queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }));

    page.getIssue.mockRejectedValue(noAnswer());
    await readOwn();
    expect(drawn()).toBe(true);
    page.getIssue.mockRejectedValue(new ApiError(404, { error: "Issue not found" }));
    await act(() =>
      queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }).catch(() => undefined)
    );
    await waitFor(() => expect(drawn()).toBe(false));

    page.getIssue.mockRejectedValue(noAnswer());
    await readOwn();
    expect(drawn()).toBe(false);
    page.getIssue.mockImplementation(async (_key, query) => {
      if (query !== undefined) throw noAnswer();
      return issue;
    });
    await readOwn();
    expect(drawn()).toBe(true);
    await act(() =>
      queryClient.fetchQuery({ ...issueQuery("CORE-1"), staleTime: 0 }).catch(() => undefined)
    );
    await act(afterFrameAndTasks);
    expect(drawn()).toBe(true);
  } finally {
    page.restore();
  }
});
