import { expect, spyOn, test } from "bun:test";
import type { AskThreadRow, IssueAskThreadRow } from "@legion/contracts";
import { act, render, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Profiler, Suspense } from "react";
import { MemoryRouter } from "react-router-dom";

import { displayTree } from "../../../__tests__/display-trees";
import { newQueryClient, signedInAsReader } from "../../../__tests__/draft-matrix-fixture";
import { rowEntryLoads } from "../../../__tests__/row-entry-loads";
import { api } from "../../../api/client";
import { issueQuery } from "../../../api/queries";
import { loadDashboardEntry } from "../../../lib/dashboard-entry";
import { addressPath, copyAddress } from "../../../lib/page-address";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ErrorBoundary } from "../../shell/ErrorBoundary";
import { historyLogKey } from "../history-log";
import { HISTORY_EXCLUDED_TYPES } from "../history-model";
import { IssuePage } from "../IssuePage";
import { AppProviders, stubReads } from "../slots/stage-fixtures";
import {
  askThreadsQuery,
  commentThreadsQuery,
  EVENTS_PAGE,
  messageThreadsQuery,
} from "./thread-reads";
import { answerThreads, ISSUE, KEY, stubWindow, threadsAt } from "./threads-view-fixture";

test("the cold new-page entry reveals ThreadRecord text and controls together", async () => {
  // The parent starts this file alone in a new process, with the observer before every app
  // preload. Neither host nor the leaf may have loaded while the test graph was evaluated.
  expect(rowEntryLoads).toEqual([]);
  await warmMarkdownRenderer();
  answerThreads();
  const client = signedInAsReader(newQueryClient());
  const captured = await client.fetchInfiniteQuery(askThreadsQuery(KEY));
  const page = captured.pages[0];
  if (page === undefined) throw new Error("the captured Threads read holds no first page");
  const source = page.threads?.find((ask) => ask.state === "open");
  if (source === undefined) throw new Error("the captured Threads page holds no open question");
  const first: AskThreadRow & IssueAskThreadRow = {
    ...source,
    question: "Unstored question",
    question_tree: displayTree("First **stored question**"),
    options: [
      {
        label: "Unstored label",
        label_tree: displayTree("[Stored label](https://example.com/batch)"),
        description: "Unstored description",
        description_tree: displayTree("Stored **description**"),
      },
    ],
  };
  const updated: typeof first = {
    ...first,
    question_tree: displayTree("Updated **stored question**"),
  };
  let current = first;
  answerThreads({ asks: () => ({ ...page, threads: [current] }) });
  client.setQueryData(askThreadsQuery(KEY).queryKey, {
    pages: [{ ...page, threads: [current] }],
    pageParams: [null],
  });
  client.setQueryData(issueQuery(KEY).queryKey, ISSUE);
  // Details' hidden pins watch this cache before History mounts its own query observer.
  // Supply the same filtered event read as History, not a stand-in query function.
  client.setQueryDefaults(historyLogKey(KEY), {
    queryFn: ({ pageParam }) =>
      api.getIssueEvents(
        KEY,
        typeof pageParam === "number"
          ? { before: pageParam, exclude_types: HISTORY_EXCLUDED_TYPES, limit: EVENTS_PAGE }
          : { exclude_types: HISTORY_EXCLUDED_TYPES, limit: EVENTS_PAGE, order: "desc" }
      ),
  });
  await Promise.all([
    client.prefetchInfiniteQuery(commentThreadsQuery(KEY)),
    client.prefetchInfiniteQuery(messageThreadsQuery(KEY, "in")),
  ]);
  const spies = stubReads();
  spies.push(spyOn(api, "getIssue").mockResolvedValue(ISSUE));
  spies.push(spyOn(api, "getIssueSubscribers").mockResolvedValue([]));
  spies.push(spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]));
  const viewport = stubWindow(1440);
  type Phase = "first" | "updated";
  let phase: Phase = "first";
  const commits: {
    phase: Phase;
    page: boolean;
    error: boolean;
    fallback: boolean;
    record: string | null;
    question: string | null;
    options: number;
    label: string | null;
    description: boolean;
    tabStop: number | undefined;
    answer: boolean;
    actions: boolean;
  }[] = [];
  function observe(): void {
    const root = document.querySelector("[data-cold-thread-proof]");
    if (root === null) throw new Error("the cold ThreadRecord proof draws no root");
    const record = root.querySelector("[data-thread-record]");
    const body = record?.querySelector<HTMLElement>("[data-ask-body]");
    const label = body?.querySelector<HTMLAnchorElement>('a[href="https://example.com/batch"]');
    commits.push({
      phase,
      page: root.querySelector("[data-issue-page]") !== null,
      error: root.querySelector('[data-testid="error-boundary"]') !== null,
      fallback: root.querySelector("[data-ask-text-fallback]") !== null,
      record: record?.getAttribute("data-thread-record") ?? null,
      question: body?.querySelector("[data-ask-question]")?.textContent ?? null,
      options: body?.querySelectorAll("[data-ask-option]").length ?? 0,
      label: label?.textContent ?? null,
      description: body?.textContent?.includes("Stored description") ?? false,
      tabStop: label?.tabIndex,
      answer:
        body !== undefined && body !== null && body.querySelector("[data-ask-answer]") !== null,
      actions:
        body !== undefined &&
        body !== null &&
        within(body).queryByRole("button", { name: "More actions" }) !== null,
    });
  }
  const query = copyAddress();
  query.set("issue_page", "new");
  const view = render(
    <MemoryRouter initialEntries={[addressPath(threadsAt(first.id), query)]}>
      <AppProviders client={client}>
        <Profiler id="cold-thread-entry" onRender={observe}>
          <div data-cold-thread-proof="">
            <ErrorBoundary region="the cold ThreadRecord">
              <Suspense fallback={<p data-cold-page-loading="">Loading page</p>}>
                <IssuePage />
              </Suspense>
            </ErrorBoundary>
          </div>
        </Profiler>
      </AppProviders>
    </MemoryRouter>
  );
  try {
    await waitFor(() => expect(commits.some((commit) => commit.page || commit.error)).toBe(true));
    const expected = (at: Phase) => ({
      phase: at,
      page: true,
      error: false,
      fallback: false,
      record: first.id,
      question: at === "first" ? "First stored question" : "Updated stored question",
      options: 1,
      label: "Stored label",
      description: true,
      tabStop: 0,
      answer: true,
      actions: true,
    });
    // Entry loading may commit its page fallback. The first revealed page may not commit an
    // empty record or a text fallback, even for one frame. This also reads an entry failure.
    expect(commits.find((commit) => commit.page || commit.error)).toEqual(expected("first"));
    expect(rowEntryLoads).toContain("IssueOutlinePage.tsx");
    expect(rowEntryLoads).toContain("dashboard-ask-text.tsx");
    expect(rowEntryLoads).not.toContain("DashboardTab.tsx");
    const field = view.container.querySelector<HTMLTextAreaElement>(
      "[data-thread-record] [data-ask-answer]"
    );
    if (field === null) throw new Error("the first ThreadRecord commit draws no answer field");
    await userEvent.setup().type(field, "Kept answer");
    phase = "updated";
    current = updated;
    act(() => {
      client.setQueryData(askThreadsQuery(KEY).queryKey, {
        pages: [{ ...page, threads: [current] }],
        pageParams: [null],
      });
    });
    await waitFor(() => expect(commits.some((commit) => commit.phase === "updated")).toBe(true));
    expect(view.container.querySelector("[data-thread-record] [data-ask-answer]")).toBe(field);
    expect(field).toHaveValue("Kept answer");
    for (const at of ["first", "updated"] as const) {
      const revealed = commits.filter(
        (commit) => commit.phase === at && (commit.page || commit.error)
      );
      expect(revealed.length).toBeGreaterThan(0);
      for (const commit of revealed) expect(commit).toEqual(expected(at));
    }
    expect(commits.some((commit) => commit.fallback)).toBe(false);
    expect(rowEntryLoads).not.toContain("DashboardTab.tsx");
  } finally {
    view.unmount();
    viewport.restore();
    for (const spy of spies) spy.mockRestore();
    client.clear();
  }
  // Calibrate the same observer with a real load, after the cold-path assertions and unmount.
  // Its earlier absence is evidence only if the observer sees Dashboard when it actually loads.
  await loadDashboardEntry();
  expect(rowEntryLoads).toContain("DashboardTab.tsx");
});
