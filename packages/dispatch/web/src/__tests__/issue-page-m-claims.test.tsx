import { expect, setSystemTime, spyOn, test } from "bun:test";
import { act, render, screen, within } from "@testing-library/react";
import { type ReactNode, useState } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../api/client";
import { liveSocketFor } from "../api/live-socket";
import { DispatchQueryClient, queryRetry, queryRetryDelay } from "../api/query-client";
import { issueStepsQuery } from "../api/queries";
import type { DispatchEvent, HandoffSummary, IssueDetails, IssueSteps } from "../api/types";
import { emptyDetailsReads } from "../features/issue-page/details-reads-fixture";
import {
  DETAILS_ATTRIBUTE,
  FilledMarginSlot,
  MarginSlotProvider,
  useMarginSlotFill,
} from "../features/issue-page/margin-slot";
import { DetailsSlot } from "../features/issue-page/slots/details";
import { AppProviders } from "../features/issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { defaultRuns } from "../features/steps/step-record-fixture";
import { displayTree } from "./display-trees";
import { onFakeClock, tick } from "./fake-clock";
import { graphNode } from "./graph-fixture";
import { installIntersectionObserver } from "./intersection-observer";
import { installFakeLiveSockets } from "./live-socket-harness";
import { userOnFakeClock } from "./user";

// The details read and the creation event share these concrete values. An issue-read
// fixture's wider types permit null labels that a newly written event does not.
const ISSUE = {
  advances: [],
  advances_revision: 0,
  artifacts: [],
  assignee: null,
  blocked_by: [],
  needs: [],
  children: [],
  claim: null,
  closed_at: null,
  components: {
    ids: [],
    inherited_from: null,
    mode: "inherit" as const,
    reason: null,
    unknown: [],
  },
  created_at: "2026-11-16T08:00:00Z",
  created_by: { id: "alice", kind: "user" as const },
  decisions_artifact_id: "",
  design_gates: [],
  due_date: null,
  external_links: [],
  holder_state: null,
  key: "CORE-1",
  labels: [],
  last_seen: null,
  last_seq: 1,
  number: 1,
  open_asks: [],
  parent: null,
  plan_artifact_id: "",
  primary_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { children: null, tasks: null },
  project: "CORE",
  rank: "U",
  referenced_by_count: 0,
  repo: null,
  resolved_repo: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  takeable_at: null,
  title: "The issue page draws one ordered body",
  updated_at: "2026-11-16T08:00:00Z",
  verification_artifact_id: "",
} satisfies IssueDetails;
const KEY = ISSUE.key;
const NOON = new Date("2026-11-16T12:00:00Z");
const CREATED: DispatchEvent = {
  actor: { id: "alice", kind: "user" },
  created_at: ISSUE.created_at,
  id: 1,
  issue_key: KEY,
  notify: false,
  payload: ISSUE,
  seq: 1,
  type: "issue.created",
};
const HANDOFF: HandoffSummary = {
  author: {
    id: "e2e-handoff-implementer",
    kind: "session",
    origin: { session_title: "Implementer (e2e)" },
  },
  created_at: "2026-11-16T08:30:00Z",
  id: "67b59873-b628-4431-bb6a-75f762f5aee4",
  issue_key: KEY,
  phase: "test",
  version: 1,
};
const RUNS: IssueSteps = {
  issue: KEY,
  tasks: [
    {
      document: null,
      needs: null,
      // The server's runs are oldest first within each task, not merged across tasks.
      steps: [defaultRuns.implement1, defaultRuns.implement2],
      task: "default",
    },
    {
      document: null,
      needs: null,
      steps: [{ ...defaultRuns.review1, task: "review" }],
      task: "review",
    },
  ],
};
const SUMMARY = "A test pass no run reports.";
const EMPTY: IssueSteps = { issue: KEY, tasks: [] };
const REFUSAL = new ApiError(500, { code: "INTERNAL", error: "refused" });

function DetailsHost(): ReactNode {
  return <FilledMarginSlot fill={useMarginSlotFill()}>{null}</FilledMarginSlot>;
}

/** Keep the whole Details panel, including any old card a change might add back, under the real
 * slot fill. Only the enclosing drawer's open state and the server answers come from the test. */
function DetailsDrawer({ initiallyOpen }: { readonly initiallyOpen: boolean }): ReactNode {
  const [open, setOpen] = useState(initiallyOpen);
  return (
    <MarginSlotProvider
      drawer={{ closedByReader: () => false, open, setOpen, setPage: () => {} }}
      drawsSlot
    >
      <DetailsSlot issue={ISSUE} route={{ key: KEY, kind: "issue" }} />
      <button onClick={() => setOpen(true)} type="button">
        Open Details drawer
      </button>
      <aside
        aria-label="Details"
        hidden={!open}
        style={open ? undefined : { display: "none" }}
        {...{ [DETAILS_ATTRIBUTE]: "" }}
      >
        <DetailsHost />
      </aside>
    </MarginSlotProvider>
  );
}

function drawDetails(
  stepsAnswer: typeof api.listSteps,
  {
    bodyAnswer = async () => ({ bodies: [], left: [] }),
    handoffs = [],
    open = true,
    path = `/issues/${KEY}`,
  }: {
    readonly bodyAnswer?: typeof api.getHandoffBodies;
    readonly handoffs?: readonly HandoffSummary[];
    readonly open?: boolean;
    readonly path?: string;
  } = {}
) {
  const reads = emptyDetailsReads();
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(ISSUE);
  const references = spyOn(api, "getReferences").mockResolvedValue({
    edges: [],
    node: graphNode({ id: KEY, issue_key: KEY, kind: "issue", ref: `dispatch://${KEY}` }),
  });
  const getBodies = spyOn(api, "getHandoffBodies").mockImplementation(bodyAnswer);
  const listSteps = spyOn(api, "listSteps").mockImplementation(stepsAnswer);
  spyOn(api, "getIssueEvents").mockResolvedValue([CREATED]);
  spyOn(api, "listHandoffs").mockResolvedValue([...handoffs]);
  const observer = installIntersectionObserver();
  const sockets = installFakeLiveSockets();
  const client = new DispatchQueryClient({
    defaultOptions: {
      queries: { retry: queryRetry, retryDelay: queryRetryDelay, staleTime: Infinity },
    },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <AppProviders client={client}>
        <DetailsDrawer initiallyOpen={open} />
      </AppProviders>
    </MemoryRouter>
  );
  return {
    client,
    getBodies,
    listSteps,
    observer,
    dispose() {
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      observer.restore();
      getIssue.mockRestore();
      references.mockRestore();
      getBodies.mockRestore();
      reads.restore();
    },
  };
}

const history = () => screen.getByTestId("issue-history");
const runIds = () =>
  [...history().querySelectorAll("[data-step-run]")].map((run) =>
    run.getAttribute("data-step-run")
  );
const handoffLine = () => history().querySelector(`[data-handoff-line="${HANDOFF.id}"]`);

function expectRefusedSteps(): void {
  expect(within(history()).getByRole("alert").textContent, "the History steps refusal").toBe(
    "Could not load the steps."
  );
  expect(within(history()).getByRole("heading", { name: "History" })).toBeVisible();
  const independent = handoffLine();
  expect(independent, "the handoff no run reports went with the failed steps read").not.toBeNull();
  expect(independent).toBeVisible();
  const created = history().querySelectorAll('[data-event-seq="1"]');
  expect(created, "the issue's creation went with the failed steps read").toHaveLength(1);
  expect(created[0]).toHaveTextContent("created the issue");
  expect(runIds(), "the failed steps read invented a run").toEqual([]);
}

// e2e/issue-page-m.e2e.ts: "the history says when the runs fail to read, with a Retry".
// Replace the browser's whole Dashboard with its actual Details slot in a closed drawer.
// The positive read after opening shows the same query path was available while shut.
test("History makes no steps read while Details is shut", async () => {
  await onFakeClock(async () => {
    setSystemTime(NOON);
    const user = userOnFakeClock();
    const view = drawDetails(
      async () => {
        throw REFUSAL;
      },
      { open: false }
    );
    try {
      await tick(5_000, 100);
      // The real slot must already have filled the hidden drawer, not be an unmounted control.
      expect(document.querySelector(`[${DETAILS_ATTRIBUTE}] [data-details-row]`)).not.toBeNull();
      expect(document.querySelector(`[${DETAILS_ATTRIBUTE}]`)).toHaveAttribute("hidden");
      expect(view.listSteps.mock.calls, "the runs were read with Details shut").toEqual([]);
      await user.click(screen.getByRole("button", { name: "Open Details drawer" }));
      await tick(0);
      expect(view.listSteps.mock.calls).toEqual([[KEY]]);
      expect(within(history()).getByRole("alert")).toBeVisible();
    } finally {
      view.dispose();
    }
  });
});

// e2e/issue-page-m.e2e.ts: "the history says when the runs fail to read, with a Retry".
// Return the three refusals at the API boundary and advance the app's real timers on a
// controlled clock instead of waiting over the wire. The heading and other entries still draw.
test("History isolates a refused steps read and catches up after 2 and 5 seconds", async () => {
  await onFakeClock(async () => {
    setSystemTime(NOON);
    const readTimes: number[] = [];
    const started = Date.now();
    const view = drawDetails(
      async () => {
        readTimes.push(Date.now() - started);
        throw REFUSAL;
      },
      { handoffs: [HANDOFF] }
    );
    try {
      await tick(0);
      expectRefusedSteps();
      expect(readTimes, "History's initial steps read").toEqual([0]);
      await tick(5_000, 100);
      expect(readTimes, "History steps read times after refusal").toEqual([0, 2_000, 5_000]);
      expectRefusedSteps();
    } finally {
      view.dispose();
    }
  });
});

// e2e/issue-page-m.e2e.ts: "the history says when the runs fail to read, with a Retry".
// Answer the post-Retry read with typed records instead of persisting seed records. Use fixed
// IDs, dates and literal order so the expected order does not depend on History's sorting.
test("History Retry reads refused steps once and draws the three runs newest first", async () => {
  await onFakeClock(async () => {
    setSystemTime(NOON);
    const user = userOnFakeClock();
    let answer: IssueSteps | undefined;
    const view = drawDetails(
      async () => {
        if (answer === undefined) throw REFUSAL;
        return answer;
      },
      { handoffs: [HANDOFF] }
    );
    try {
      await tick(5_000, 100);
      expect(view.listSteps.mock.calls).toEqual([[KEY], [KEY], [KEY]]);
      expect(runIds()).toEqual([]);
      answer = RUNS;
      await user.click(within(history()).getByRole("button", { name: /^Retry$/u }));
      await tick(0);
      expect(runIds(), "retried History runs newest first").toEqual([
        "implement-2",
        "review-1",
        "implement-1",
      ]);
      expect(within(history()).queryByRole("alert")).toBeNull();
      expect(handoffLine()).toBeVisible();
      expect(view.listSteps.mock.calls, "Retry read the steps exactly once").toEqual([
        [KEY],
        [KEY],
        [KEY],
        [KEY],
      ]);
    } finally {
      view.dispose();
    }
  });
});

// e2e/issue-page-m.e2e.ts: "the history says when the runs fail to read, with a Retry".
// Open the /activity route, deliver the near-entry observer notification that scrolling supplied,
// and return the 500 and body through the API boundary. This case does not measure the viewport.
test("History Retry reads a refused handoff body once without removing its metadata", async () => {
  await warmMarkdownRenderer();
  const summaryTree = displayTree(SUMMARY);
  if (summaryTree === undefined) throw new Error("the handoff summary fixture did not parse");
  await onFakeClock(async () => {
    setSystemTime(NOON);
    const user = userOnFakeClock();
    let refusing = true;
    const view = drawDetails(async () => RUNS, {
      async bodyAnswer() {
        if (refusing) throw REFUSAL;
        return {
          bodies: [
            {
              body: JSON.stringify({ summary: SUMMARY }),
              field_trees: { "/summary": summaryTree },
              id: HANDOFF.id,
            },
          ],
          left: [],
        };
      },
      handoffs: [HANDOFF],
      open: false,
      path: `/issues/${KEY}/activity`,
    });
    try {
      await tick(0);
      const entry = history().querySelector<HTMLElement>(
        `[data-history-entry="handoff:${HANDOFF.id}"]`
      );
      if (entry === null) throw new Error("the handoff seed drew no entry");
      const row = within(entry);
      const line = handoffLine()?.textContent;
      expect(line).toContain("recorded the test handoff, version 1");
      expect(line).toContain("Implementer (e2e)");
      expect(entry.querySelectorAll("time")).toHaveLength(1);
      await act(async () => {
        for (const element of view.observer.observed()) {
          if (entry.contains(element)) view.observer.show(element);
        }
      });
      await tick(0);
      expect(row.getByRole("alert").textContent, "the handoff body refusal").toBe(
        "Could not load the handoff."
      );
      expect(handoffLine()?.textContent).toBe(line);
      expect(entry.querySelectorAll("time")).toHaveLength(1);
      expect(entry.querySelectorAll("[data-handoff-field]")).toHaveLength(0);
      expect(view.getBodies.mock.calls).toEqual([[KEY, [HANDOFF.id]]]);
      refusing = false;
      await user.click(row.getByRole("button", { name: /^Retry$/u }));
      await tick(0);
      expect(row.getAllByText(SUMMARY, { exact: true })).toHaveLength(1);
      expect(row.queryByRole("alert")).toBeNull();
      expect(handoffLine()?.textContent).toBe(line);
      expect(view.getBodies.mock.calls, "Retry read the handoff body exactly once").toEqual([
        [KEY, [HANDOFF.id]],
        [KEY, [HANDOFF.id]],
      ]);
    } finally {
      view.dispose();
    }
  });
});

// e2e/issue-page-m.e2e.ts: "an issue with no run draws no run entry".
// Return the successful empty result directly rather than seed another issue's runs. Check the
// completed read, then look for the retired Steps card in the whole Details panel, not History.
test("History draws no run or failure for an answered empty steps list", async () => {
  await onFakeClock(async () => {
    setSystemTime(NOON);
    const view = drawDetails(async () => EMPTY);
    try {
      await tick(0);
      expect(view.listSteps.mock.calls).toEqual([[KEY]]);
      expect(view.client.getQueryState(issueStepsQuery(KEY).queryKey)?.status).toBe("success");
      const created = history().querySelectorAll('[data-event-seq="1"]');
      expect(created).toHaveLength(1);
      expect(created[0]).toHaveTextContent("created the issue");
      expect(runIds()).toEqual([]);
      expect(
        within(history()).queryByRole("alert"),
        "an answered empty steps list drew a failure"
      ).toBeNull();
      expect(
        within(screen.getByRole("complementary", { name: "Details" })).queryByTestId("issue-steps"),
        "Details drew the old Steps panel beside History"
      ).toBeNull();
    } finally {
      view.dispose();
    }
  });
});
