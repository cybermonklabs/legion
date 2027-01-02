import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  ArtifactBlock,
  DispatchEvent,
  IssueSteps,
  StepRecord,
} from "@legion/contracts";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { ApiError, api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stepRecord } from "../steps/step-record-fixture";
import { PlanTab } from "./PlanTab";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const currentDocument = { artifact_id: "artifact-2", version: 7 };

const parentPlan: Artifact = {
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-2",
  issue_key: "CORE-1",
  kind: "doc",
  name: "plan.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/plan-md",
  role: "plan",
  session_id: null,
  slug: "plan-md",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-10-01T00:00:00Z",
      named: false,
      number: 7,
      summary: null,
    },
  ],
};

function planBlocks(bound: string | null): ArtifactBlock[] {
  return ["parser-workflow", "docs"].map((id, index) => ({
    ...(bound !== null && id === "parser-workflow"
      ? { attributes: [{ kind: "issue", name: "issue", value: `dispatch://${bound}` }] }
      : {}),
    from: index * 10,
    id,
    references: { asks: 0, comments: 0 },
    to: index * 10 + 5,
    token: `sha256:${id}`,
    type: "plan_task",
  }));
}

type StepsTask = NonNullable<IssueSteps["tasks"]>[number];

function parentSteps(bound: Partial<StepsTask> = {}): IssueSteps {
  return {
    issue: "CORE-1",
    tasks: [
      {
        document: currentDocument,
        needs: [],
        planned: [],
        steps: [],
        task: "parser-workflow",
        ...bound,
      },
      {
        document: currentDocument,
        needs: [],
        planned: [],
        steps: [stepRecord({ agent: "docsAgent", id: "docs-run", task: "docs" })],
        task: "docs",
      },
    ],
  };
}

const failedAttempt = stepRecord({
  agent: "firstParser",
  ended_at: "2026-11-16T09:40:00Z",
  id: "parser-attempt-1",
  issue: "CORE-2",
  result: "failed",
  returned_to: 1,
  started_at: "2026-11-16T09:00:00Z",
  step: 1,
  task: "parser",
});

const replacement = stepRecord({
  agent: "secondParser",
  attempt: 2,
  ended_at: "2026-11-16T10:40:00Z",
  id: "parser-attempt-2",
  issue: "CORE-2",
  started_at: "2026-11-16T10:00:00Z",
  step: 1,
  task: "parser",
});

function childSteps(...steps: StepRecord[]): IssueSteps {
  return {
    issue: "CORE-2",
    tasks: [
      { document: { artifact_id: "child-plan", version: 1 }, needs: [], steps, task: "parser" },
    ],
  };
}

const mergeCommit = "49513b59b086d344617f9ad2860377a9d4abd34f";

function closeRead(fields: Record<string, unknown>) {
  return {
    blockers: [],
    close_request_id: null,
    disposition: null,
    issue: "CORE-2",
    request: null,
    revision: 30,
    state: "open",
    ...fields,
  };
}

const pendingVerification = closeRead({
  blockers: [
    {
      checks: [
        {
          check: "parser-production",
          merge_commit: mergeCommit,
          pull_request: 1,
          repository: "example-org/source",
        },
      ],
      count: 1,
      keys: ["parser-production"],
      rule: "CLOSE_CHECK_PENDING",
    },
  ],
});

const verified = closeRead({
  close_request_id: "5d2f3a8e-8f4b-4c0e-9a57-3f1f7b8c2d10",
  disposition: "verified",
  revision: 31,
  state: "closed",
});

const undelivered = closeRead({
  blockers: [{ count: 1, keys: ["parser"], rule: "CLOSE_DELIVERY_MISSING" }],
});

const refused = () => new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "issue not found" });

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

function renderPlan({
  bound = "CORE-2",
  child,
  childSeen = true,
  close,
  parent,
  path = "/issues/CORE-1/plan?task=parser-workflow",
}: {
  bound?: string | null;
  child: () => IssueSteps;
  childSeen?: boolean;
  close: () => unknown;
  parent: () => IssueSteps;
  path?: string;
}) {
  const listSteps = spyOn(api, "listSteps").mockImplementation(async (key: string) => {
    if (key === "CORE-1") return parent();
    if (key === "CORE-2") return child();
    throw new Error(`no steps read of ${key} is expected`);
  });
  const get = spyOn(api, "get").mockImplementation((async (
    pattern: string,
    params: { key?: string }
  ) => {
    if (pattern === "/api/v2/issues/{key}/close" && params.key === "CORE-2") return close();
    throw new Error(`no read of ${pattern} is expected`);
  }) as typeof api.get);
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks").mockResolvedValue(planBlocks(bound));
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (ref: string) => {
    throw new Error(`no graph read of ${ref} is expected`);
  });
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) =>
      ref === "dispatch://CORE-2"
        ? { gone: !childSeen, kind: "issue", name: childSeen ? "Build the parser" : "", ref }
        : ref === "dispatch://CORE-3"
          ? { gone: false, kind: "issue", name: "Build the parser again", ref }
          : { gone: false, kind: "block", name: "", ref }
    ),
  }));
  const client = new DispatchQueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <PlanTab artifact={parentPlan} documentHasWords issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    client.clear();
    for (const spy of [listSteps, get, getArtifactBlocks, getReferences, names]) spy.mockRestore();
  };
  return { client, get, listSteps, names };
}

const settled = { timeout: 2_000 };

async function card(task: string): Promise<HTMLElement> {
  const cards = await screen.findAllByTestId("plan-task");
  const found = cards.find((element) => element.dataset.planTask === task);
  if (found === undefined) throw new Error(`no card of task ${task}`);
  return found;
}

function cardNow(task: string): HTMLElement {
  const found = screen
    .getAllByTestId("plan-task")
    .find((element) => element.dataset.planTask === task);
  if (found === undefined) throw new Error(`no card of task ${task}`);
  return found;
}

function childLinks(element: HTMLElement): string[] {
  return [...element.querySelectorAll('a[href^="/issues/CORE-2"]')].map(
    (link) => link.getAttribute("href") ?? ""
  );
}

function issueLinks(element: HTMLElement): string[] {
  return [...element.querySelectorAll('a[href^="/issues/CORE-2"], a[href^="/issues/CORE-3"]')].map(
    (link) => link.getAttribute("href") ?? ""
  );
}

function runsOf(table: HTMLElement): (string | null)[] {
  return within(table)
    .getAllByRole("row")
    .slice(1)
    .map((row) => row.getAttribute("data-step-run"));
}

test("a task bound to a child issue shows the child's attempts, a failed one and its replacement, and no run of its own", async () => {
  const user = userEvent.setup();
  const { listSteps } = renderPlan({
    child: () => childSteps(failedAttempt, replacement),
    close: () => pendingVerification,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
    path: "/issues/CORE-1/plan",
  });
  const shown = await card("parser-workflow");
  const bound = within(shown);
  expect(await bound.findByRole("link", { name: "CORE-2" }, settled)).toHaveAttribute(
    "href",
    "/issues/CORE-2"
  );
  await user.click(bound.getByRole("button", { name: "Steps and runs" }));

  const child = within(await bound.findByTestId("plan-task-child", {}, settled));
  const table = await child.findByRole("table", { name: "Steps of task parser" }, settled);
  expect(runsOf(table)).toEqual(["parser-attempt-1", "parser-attempt-2"]);
  const [first, second] = within(table).getAllByRole("row").slice(1);
  expect(first?.textContent).toContain("failed, returned to step 1");
  expect(second?.textContent).toContain("passed");
  expect(bound.queryByRole("table", { name: "Steps of task parser-workflow" })).toBeNull();
  expect(bound.queryByText("No step of task parser-workflow has run yet.")).toBeNull();
  expect(listSteps.mock.calls.map(([key]) => key).sort()).toEqual(["CORE-1", "CORE-2"]);
  expect(childLinks(shown)).toEqual(["/issues/CORE-2"]);
});

test("a closed card links once to its bound child and reads no steps", async () => {
  const { get, listSteps } = renderPlan({
    child: () => childSteps(failedAttempt),
    close: () => pendingVerification,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
    path: "/issues/CORE-1/plan",
  });
  const shown = await card("parser-workflow");
  expect(await within(shown).findByRole("link", { name: "CORE-2" }, settled)).toHaveAttribute(
    "href",
    "/issues/CORE-2"
  );
  expect(childLinks(shown)).toEqual(["/issues/CORE-2"]);
  expect(childLinks(await card("docs"))).toEqual([]);
  expect(within(shown).queryByTestId("plan-task-child")).toBeNull();
  expect(listSteps).not.toHaveBeenCalled();
  expect(get).not.toHaveBeenCalled();
});

test("a bound child with no attempt yet is linked once and says no step has run", async () => {
  const shownRuns = renderPlan({
    child: () => ({ issue: "CORE-2", tasks: [] }),
    close: () => undelivered,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
  });
  const shown = await card("parser-workflow");
  const child = within(await within(shown).findByTestId("plan-task-child", {}, settled));
  expect(await child.findByText("No step of CORE-2 has run yet.", {}, settled)).toBeDefined();
  expect(child.getByTestId("plan-task-child-state").dataset.planChildState).toBe("not-delivered");
  expect(child.queryByRole("table")).toBeNull();
  expect(within(shown).queryByText("No step of task parser-workflow has run yet.")).toBeNull();
  expect(childLinks(shown)).toEqual(["/issues/CORE-2"]);
  expect(shownRuns.listSteps).toHaveBeenCalledWith("CORE-2");
});

test.each([
  {
    close: pendingVerification,
    label: "Delivered, pending verification",
    state: "pending-verification",
    waits: ["Pending verification: parser-production (example-org/source#1 at 49513b59b0)"],
  },
  { close: verified, label: "Delivered and verified", state: "verified", waits: [] },
  {
    close: undelivered,
    label: "Not delivered",
    state: "not-delivered",
    waits: ["Not delivered: parser"],
  },
])("a bound child's verified close reads as $state", async ({ close, label, state, waits }) => {
  renderPlan({
    child: () => childSteps(failedAttempt, replacement),
    close: () => close,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
  });
  const bound = within(await card("parser-workflow"));
  const shown = await bound.findByTestId("plan-task-child-state", {}, settled);
  expect(shown.textContent).toBe(label);
  expect(shown.dataset.planChildState).toBe(state);
  const listed = bound.queryByRole("list", { name: "What the close of CORE-2 waits on" });
  expect(
    listed === null
      ? []
      : within(listed)
          .getAllByRole("listitem")
          .map((item) => item.textContent)
  ).toEqual([...waits]);
  const text = (await card("parser-workflow")).textContent ?? "";
  expect(/pending verification/i.test(text)).toBe(state === "pending-verification");
});

test("a reader whom the child's reads refuse sees nothing of the child", async () => {
  const { get, listSteps } = renderPlan({
    child: () => {
      throw refused();
    },
    close: () => {
      throw refused();
    },
    childSeen: false,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
  });
  const bound = await card("parser-workflow");
  expect(
    await within(bound).findByText("No step of task parser-workflow has run yet.", {}, settled)
  ).toBeDefined();
  expect(listSteps).toHaveBeenCalledWith("CORE-2");
  expect(get).toHaveBeenCalled();
  expect(within(bound).queryByTestId("plan-task-child")).toBeNull();
  expect(bound.textContent).not.toMatch(/CORE-2|verif|parser-attempt/i);
  expect(childLinks(bound)).toEqual([]);
  expect(screen.queryByRole("alert")).toBeNull();
});

test("a task with no bound child keeps its own runs and reads no other issue", async () => {
  const { get, listSteps } = renderPlan({
    bound: null,
    child: () => childSteps(failedAttempt),
    close: () => pendingVerification,
    parent: () =>
      parentSteps({
        steps: [
          stepRecord({
            agent: "ownAgent",
            id: "own-run",
            plan_document: currentDocument,
            task: "parser-workflow",
          }),
        ],
      }),
  });
  const bound = within(await card("parser-workflow"));
  const table = await bound.findByRole("table", { name: "Steps of task parser-workflow" }, settled);
  expect(within(table).getByRole("cell", { name: "ownAgent" })).toBeDefined();
  expect(bound.queryByTestId("plan-task-child")).toBeNull();
  expect(bound.queryByRole("link", { name: "CORE-2" })).toBeNull();
  expect(listSteps.mock.calls.map(([key]) => key)).not.toContain("CORE-2");
  expect(get).not.toHaveBeenCalled();
});

test("a card whose edited block binds another child than the plan registered names the block's child until the steps read answers, then only the registered one", async () => {
  const user = userEvent.setup();
  const { listSteps } = renderPlan({
    bound: "CORE-3",
    child: () => childSteps(failedAttempt, replacement),
    close: () => pendingVerification,
    parent: () => parentSteps({ child_issue: "CORE-2" }),
    path: "/issues/CORE-1/plan",
  });
  const shown = await card("parser-workflow");
  const bound = within(shown);
  expect(await bound.findByRole("link", { name: "CORE-3" }, settled)).toHaveAttribute(
    "href",
    "/issues/CORE-3"
  );
  expect(issueLinks(shown)).toEqual(["/issues/CORE-3"]);
  expect(listSteps).not.toHaveBeenCalled();

  await user.click(bound.getByRole("button", { name: "Steps and runs" }));
  const child = within(await bound.findByTestId("plan-task-child", {}, settled));
  const table = await child.findByRole("table", { name: "Steps of task parser" }, settled);
  expect(runsOf(table)).toEqual(["parser-attempt-1", "parser-attempt-2"]);
  expect(await bound.findByRole("link", { name: "CORE-2" }, settled)).toHaveAttribute(
    "href",
    "/issues/CORE-2"
  );
  expect(issueLinks(shown)).toEqual(["/issues/CORE-2"]);
  expect(bound.getByTestId("plan-task-child").dataset.planChild).toBe("CORE-2");
  expect(shown.textContent).not.toContain("CORE-3");
  expect(listSteps.mock.calls.map(([key]) => key).sort()).toEqual(["CORE-1", "CORE-2"]);
});

test("a card whose edited block binds another child than the plan registered links no child once the steps read answers, when the reader cannot see the registered one", async () => {
  const user = userEvent.setup();
  const { names } = renderPlan({
    bound: "CORE-3",
    child: () => {
      throw refused();
    },
    childSeen: false,
    close: () => {
      throw refused();
    },
    parent: () => parentSteps({ child_issue: "CORE-2" }),
    path: "/issues/CORE-1/plan",
  });
  const shown = await card("parser-workflow");
  const bound = within(shown);
  expect(await bound.findByRole("link", { name: "CORE-3" }, settled)).toBeDefined();

  await user.click(bound.getByRole("button", { name: "Steps and runs" }));
  expect(
    await bound.findByText("No step of task parser-workflow has run yet.", {}, settled)
  ).toBeDefined();
  expect(issueLinks(shown)).toEqual([]);
  await waitFor(
    () => expect(names.mock.calls.some(([refs]) => refs.includes("dispatch://CORE-2"))).toBe(true),
    settled
  );
  await act(async () => {
    await Promise.all(names.mock.results.map((result) => result.value));
  });
  expect(issueLinks(shown)).toEqual([]);
  expect(bound.queryByTestId("plan-task-child")).toBeNull();
  expect(shown.textContent).not.toMatch(/CORE-[23]/);
});

const childEvent = {
  actor: { id: "legion-daemon:CORE", kind: "session" },
  created_at: "2026-11-16T10:40:00Z",
  issue_key: "CORE-2",
  notify: false,
  project: "CORE",
} as const;

const childReleased: DispatchEvent = {
  ...childEvent,
  id: 40,
  payload: {
    claim: null,
    key: "CORE-2",
    previous_claim: {
      actor: { id: "legion-core-core-2-implementer", kind: "session" },
      at: "2026-11-16T10:00:00Z",
    },
    reason: "released",
    repo: null,
    resolved_repo: null,
    status: "in_progress",
  },
  seq: 8,
  type: "issue.released",
};

const childCheckState: DispatchEvent = {
  ...childEvent,
  actor: { id: "dispatch-check-states", kind: "system" },
  id: 41,
  payload: {
    check: "parser-production",
    check_artifact_id: "child-verification",
    check_version: 1,
    checks: ["parser-production"],
    ci_case: "",
    head: mergeCommit,
    issue: "CORE-2",
    pull_requests: [1],
    reason: "no_result",
    repo: "example-org/source",
    results: [],
    roles: [],
    serial: 1,
    state: "no",
  },
  seq: 9,
  type: "check.state_changed",
};

test("the card follows the child's events: a replacement attempt and then its pending verification", async () => {
  await onFakeClock(async () => {
    let child = childSteps(failedAttempt);
    let close = undelivered;
    const { client } = renderPlan({
      child: () => child,
      close: () => close,
      parent: () => parentSteps({ child_issue: "CORE-2" }),
    });
    await tick(1_000);
    const bound = within(cardNow("parser-workflow"));
    const table = () => bound.getByRole("table", { name: "Steps of task parser" });
    expect(runsOf(table())).toEqual(["parser-attempt-1"]);
    expect(bound.getByTestId("plan-task-child-state").dataset.planChildState).toBe("not-delivered");

    child = childSteps(failedAttempt, replacement);
    act(() => refreshQueries(client, eventRefreshTargets(childReleased)));
    await tick(1_500);
    expect(runsOf(table())).toEqual(["parser-attempt-1", "parser-attempt-2"]);

    close = pendingVerification;
    act(() => refreshQueries(client, eventRefreshTargets(childCheckState)));
    await tick(1_500);
    expect(bound.getByTestId("plan-task-child-state").dataset.planChildState).toBe(
      "pending-verification"
    );
  });
});
