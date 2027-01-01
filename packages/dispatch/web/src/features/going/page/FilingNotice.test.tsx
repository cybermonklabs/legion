import { afterEach, expect, jest, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";

import { eventRefreshTargets } from "../../../api/event-refresh";
import { owedRefreshes, refreshQueries } from "../../../api/query-refresh";
import type { DispatchEvent } from "../../../api/types";
import {
  give,
  type StandIn,
  standInServer,
  startKeys,
  writes,
} from "../plan-card/plan-bar-fixture";
import { changePlan, changeRun, planRow } from "../plan-card/plan-fixture";
import type { ChangeRun } from "../plan-card/run-api";
import { FilingNotice } from "./FilingNotice";
import { keepFiling, keptFiling, resetFiling } from "./filing-store";

const LOGIN = "ana@example.com";

const WORDS = "the sextant rota is nowhere written down";

const REFUSED = "possible duplicate of DEMO-7";

const PLACE = {
  context: {
    block: "",
    blocks: [],
    issue: "DEMO-6",
    issues: [],
    path: "/issues/DEMO-6",
    project: "DEMO",
    selection: "",
    session: "",
  },
  scope: undefined,
};

const filing = changePlan(
  [
    planRow(0, {
      after: { title: "Write down the sextant rota" },
      class: "create_plain",
      created: "DEMO-31",
      issue: undefined,
      item: "DEMO",
      state: "done",
    }),
  ],
  { state: "done" }
);

const filed = changeRun({
  issues: ["DEMO-31"],
  line: "file",
  plan: filing,
  state: "done",
  undoable: true,
  words: WORDS,
});

let stop: (() => void) | undefined;

let at = "/";

afterEach(() => {
  stop?.();
  stop = undefined;
  act(() => resetFiling());
  jest.useRealTimers();
});

function Where(): null {
  at = useLocation().pathname;
  return null;
}

const UNDO = "PUT /api/v2/going-runs/run-1/reversal";

function undoAnswer(ok: boolean) {
  return {
    lines: [{ fields: [{ field: "state", message: "", ok }], plan: filing.plan, row: 0 }],
    run: filed.id,
  };
}

interface Shown {
  readonly queryClient: QueryClient;
  readonly rerender: () => void;
  readonly server: StandIn;
}

// Shows the notice of the kept filing of the run. The server undoes the filing, and a start makes
// a filing run.
function show(run: ChangeRun, barOpen = false): Shown {
  const server = standInServer({ made: { line: "file" }, saved: [run] });
  server.answers.set(UNDO, () => undoAnswer(true));
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  act(() =>
    keepFiling({
      mode: undefined,
      context: PLACE.context,
      login: LOGIN,
      place: PLACE,
      project: "DEMO",
      run: run.id,
      words: WORDS,
    })
  );
  const tree = () => (
    <MemoryRouter initialEntries={["/issues/DEMO-6"]}>
      <QueryClientProvider client={queryClient}>
        <Where />
        <FilingNotice barOpen={barOpen} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree());
  stop = () => {
    server.stopStandIn();
    view.unmount();
    queryClient.clear();
  };
  return { queryClient, rerender: () => view.rerender(tree()), server };
}

async function notice(): Promise<HTMLElement> {
  return waitFor(() => {
    const found = screen.getByTestId("going-filing");
    expect(found.getAttribute("data-filing")).not.toBe("working");
    return found;
  });
}

function burstOn(issue: string): DispatchEvent[] {
  return (["issue.updated", "comment.created", "issue.updated"] as const).map(
    (type, at) =>
      ({
        actor: { id: "bob", kind: "user" },
        created_at: "2027-01-01T00:00:00Z",
        id: 2 + at,
        issue_key: issue,
        notify: true,
        payload: { changed: ["status", "closed_at"], key: issue, project: "DEMO" },
        project: "DEMO",
        seq: 2 + at,
        type,
      }) as DispatchEvent
  );
}

test("an Undo of the filing made in another tab reaches the notice with one read for the filed issue's burst of events, and the next burst reads nothing", async () => {
  const asServed = { ...filed, issues: [] };
  const { queryClient, server } = show(asServed);
  await notice();
  const before = server.reads.length;
  server.runs.set(asServed.id, {
    ...asServed,
    reversals: undoAnswer(true).lines,
    undoable: false,
  });
  const burst = burstOn("DEMO-31").flatMap((event) => eventRefreshTargets(event, LOGIN));
  act(() => refreshQueries(queryClient, burst));
  await waitFor(
    () => {
      expect(screen.getByTestId("going-filing").textContent).toBe(
        "Filed DEMO-31 and closed it again."
      );
    },
    { timeout: 3_000 }
  );
  expect(server.reads.length - before).toBe(1);
  act(() => refreshQueries(queryClient, burst));
  expect(owedRefreshes(queryClient)).toBe(0);
  expect(server.reads.length - before).toBe(1);
});

test("once the issue is filed, the page's notice names it and offers Open and Undo, and says it once to a screen reader", async () => {
  show(filed);
  const shown = await notice();
  expect(shown.getAttribute("data-filing")).toBe("filed");
  expect(shown.textContent).toBe("Filed DEMO-31 “Write down the sextant rota”.OpenUndo");
  expect(screen.getByRole("button", { name: "Open" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Undo" })).toBeTruthy();
  expect(screen.getByRole("status").textContent).toBe(
    "Filed DEMO-31 “Write down the sextant rota”."
  );
  expect(screen.getAllByRole("status")).toHaveLength(1);
});

test("a filing still at work shows Filing in its project with a spinner, and no button", async () => {
  show(changeRun({ line: "file", state: "working", words: WORDS }));
  const shown = await waitFor(() => screen.getByTestId("going-filing"));
  expect(shown.getAttribute("data-filing")).toBe("working");
  expect(shown.textContent).toBe("Filing in DEMO…");
  expect(screen.queryByRole("button")).toBeNull();
});

test("the notice of a filed issue goes after 10 s, and stays while the pointer is on it", async () => {
  show(filed);
  const shown = await notice();
  const user = userEvent.setup({ delay: null });
  await user.hover(shown);
  jest.useFakeTimers();
  act(() => jest.advanceTimersByTime(12_000));
  expect(screen.queryByTestId("going-filing")).not.toBeNull();
  await user.unhover(shown);
  act(() => jest.advanceTimersByTime(9_000));
  expect(screen.queryByTestId("going-filing")).not.toBeNull();
  act(() => jest.advanceTimersByTime(1_500));
  expect(screen.queryByTestId("going-filing")).toBeNull();
  expect(keptFiling()).toBeUndefined();
});

test("a new render of the notice of a filed issue does not start its 10 s again", async () => {
  const { rerender } = show(filed);
  const shown = await notice();
  const user = userEvent.setup({ delay: null });
  await user.hover(shown);
  jest.useFakeTimers();
  await user.unhover(shown);
  act(() => jest.advanceTimersByTime(9_000));
  rerender();
  act(() => jest.advanceTimersByTime(1_500));
  expect(screen.queryByTestId("going-filing")).toBeNull();
});

test("Undo in the notice closes the filed issue and says so", async () => {
  const { server } = show(filed);
  await notice();
  act(() => screen.getByRole("button", { name: "Undo" }).click());
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toBe(
      "Filed DEMO-31 and closed it again."
    );
  });
  expect(server.sent.map((one) => `${one.method} ${one.path}`)).toContain(UNDO);
});

test("an Undo that kept the filed issue says that nothing was undone, and keeps Open", async () => {
  const { server } = show(filed);
  server.answers.set(UNDO, () => undoAnswer(false));
  await notice();
  act(() => screen.getByRole("button", { name: "Undo" }).click());
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toBe(
      "Filed DEMO-31 “Write down the sextant rota”. Nothing undone.Open"
    );
  });
});

test("Open in the notice opens the filed issue, and the page did not move before it", async () => {
  show(filed);
  await notice();
  expect(at).toBe("/issues/DEMO-6");
  act(() => screen.getByRole("button", { name: "Open" }).click());
  expect(at).toBe("/issues/DEMO-31");
  expect(screen.queryByTestId("going-filing")).toBeNull();
});

test("no notice shows while the bar is open", async () => {
  show(filed, true);
  await act(async () => {
    await Promise.resolve();
  });
  expect(screen.queryByTestId("going-filing")).toBeNull();
});

test("what the run left out of the filed issue is part of the notice", async () => {
  const { server } = show(filed);
  await notice();
  await waitFor(() => {
    expect(server.streams.map((one) => one.path)).toContain("/api/v2/going-runs/run-1/events");
  });
  await give(server, "run-1", "call", { label: "Left out: the spec of DEMO-31" });
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toContain(
      "Filed DEMO-31 “Write down the sextant rota”. Left out: the spec of DEMO-31"
    );
  });
});

const filedNothing = changeRun({
  line: "file",
  plan: changePlan(
    [
      planRow(0, {
        after: { title: "Write down the sextant rota" },
        class: "create_plain",
        issue: undefined,
        item: "DEMO",
        reason: REFUSED,
        state: "failed",
      }),
    ],
    { state: "done" }
  ),
  state: "failed",
  words: WORDS,
});

test("a filing that filed nothing says why and offers Try again, which files the words again", async () => {
  const { server } = show(filedNothing);
  const shown = await notice();
  expect(shown.getAttribute("data-filing")).toBe("failed");
  expect(shown.textContent).toContain(`Dispatch filed no issue: ${REFUSED}`);
  act(() => screen.getByRole("button", { name: "Try again" }).click());
  const starts = () => writes(server, "POST", "/api/v2/going-runs");
  await waitFor(() => {
    expect(starts()).toHaveLength(1);
  });
  expect(starts()[0]).toMatchObject({ kind: "new_issue", line: "file", words: WORDS });
});

test("a Try again whose answer is lost says the issue may have been made, and the next Try again sends the same key", async () => {
  let answers = 0;
  let release: () => void = () => undefined;
  const { server } = show(filedNothing);
  server.answers.set("POST /api/v2/going-runs", () => {
    answers += 1;
    if (answers === 1) return Promise.reject(new TypeError("the connection was lost"));
    return new Promise((resolve) => {
      release = () => resolve(changeRun({ id: "run-2", line: "file" }));
    });
  });
  await notice();
  await act(async () => screen.getByRole("button", { name: "Try again" }).click());
  expect(screen.getByTestId("going-filing").textContent).toContain("The issue may have been made");
  await act(async () => {
    screen.getByRole("button", { name: "Try again" }).click();
    screen.getByRole("button", { name: "Try again" }).click();
  });
  const [first, second, third] = startKeys(server);
  expect(first).toBeString();
  expect(second).toBe(first);
  expect(third).toBeUndefined();
  await act(async () => release());
});
