import { afterEach, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";

import { holdStreams } from "../../../__tests__/held-streams";
import { ApiError, api } from "../../../api/client";
import { eventRefreshTargets } from "../../../api/event-refresh";
import { owedRefreshes, refreshQueries } from "../../../api/query-refresh";
import type { DispatchEvent } from "../../../api/types";
import { changePlan, changeRun, planRow } from "../plan-card/plan-fixture";
import type { ChangeRun } from "../plan-card/run-api";
import { FilingNotice } from "./FilingNotice";
import { keepFiling, keptFiling, resetFiling } from "./filing-store";

const LOGIN = "ana@example.com";

const WORDS = "the sextant rota is nowhere written down";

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

function undoAnswer(ok: boolean) {
  return {
    lines: [{ fields: [{ field: "state", message: "", ok }], plan: filing.plan, row: 0 }],
    run: filed.id,
  };
}

function show(
  run: ChangeRun,
  barOpen = false,
  undone = true,
  started: () => Promise<unknown> = () =>
    Promise.resolve({ ...changeRun({ id: "run-2", line: "file" }) })
) {
  const sent: { method: string; path: string; body: unknown; key: string | undefined }[] = [];
  let served = run;
  let gets = 0;
  const spies = [
    spyOn(api, "get").mockImplementation((() => {
      gets += 1;
      return Promise.resolve(structuredClone(served));
    }) as unknown as typeof api.get),
    spyOn(api, "send").mockImplementation(((
      request: {
        readonly body: unknown;
        readonly method: string;
        readonly path: string;
      },
      bounds?: { readonly key?: string }
    ) => {
      sent.push({
        body: request.body,
        key: bounds?.key,
        method: request.method,
        path: request.path,
      });
      if (request.path.endsWith("/reversal")) {
        return Promise.resolve(undoAnswer(undone));
      }
      return started();
    }) as unknown as typeof api.send),
  ];
  const held = holdStreams();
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
  let open = barOpen;
  const tree = () => (
    <MemoryRouter initialEntries={["/issues/DEMO-6"]}>
      <QueryClientProvider client={queryClient}>
        <Where />
        <FilingNotice barOpen={open} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(tree());
  stop = () => {
    for (const spy of spies) spy.mockRestore();
    held.readStream.mockRestore();
    view.unmount();
    queryClient.clear();
  };
  return {
    bar: (next: boolean) => {
      open = next;
      act(() => view.rerender(tree()));
    },
    gets: () => gets,
    queryClient,
    reads: held.reads,
    rerender: () => view.rerender(tree()),
    sent,
    serve: (next: ChangeRun) => {
      served = next;
    },
  };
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
  const page = show(asServed);
  await notice();
  const before = page.gets();
  page.serve({ ...asServed, reversals: undoAnswer(true).lines, undoable: false });
  const burst = burstOn("DEMO-31").flatMap((event) => eventRefreshTargets(event, LOGIN));
  act(() => refreshQueries(page.queryClient, burst));
  await waitFor(
    () => {
      expect(screen.getByTestId("going-filing").textContent).toBe(
        "Filed DEMO-31 and closed it again."
      );
    },
    { timeout: 3_000 }
  );
  expect(page.gets() - before).toBe(1);
  act(() => refreshQueries(page.queryClient, burst));
  expect(owedRefreshes(page.queryClient)).toBe(0);
  expect(page.gets() - before).toBe(1);
});

test("once the issue is filed, the page's notice names it and offers Open and Undo, and says it once to a screen reader", async () => {
  show(filed);
  const shown = await notice();
  expect(shown.getAttribute("data-filing")).toBe("filed");
  expect(shown.textContent).toBe("Filed DEMO-31.OpenUndo");
  expect(screen.getByRole("button", { name: "Open" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Undo" })).toBeTruthy();
  expect(screen.getByRole("status").textContent).toBe("Filed DEMO-31.");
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
  const { sent } = show(filed);
  await notice();
  act(() => screen.getByRole("button", { name: "Undo" }).click());
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toBe(
      "Filed DEMO-31 and closed it again."
    );
  });
  expect(sent.map((one) => `${one.method} ${one.path}`)).toContain(
    "PUT /api/v2/going-runs/run-1/reversal"
  );
});

test("an Undo that kept the filed issue says that nothing was undone, and keeps Open", async () => {
  show(filed, false, false);
  await notice();
  act(() => screen.getByRole("button", { name: "Undo" }).click());
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toBe(
      "Filed DEMO-31. Nothing undone.Open"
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
  const { reads } = show(filed);
  await notice();
  const stream = await waitFor(() => {
    const found = reads.find((one) => one.path === "/api/v2/going-runs/run-1/events");
    expect(found).toBeDefined();
    return found;
  });
  await act(async () => {
    stream?.give(
      `id: 1\nevent: call\ndata: ${JSON.stringify({ label: "Left out: the spec of DEMO-31" })}\n\n`
    );
    await new Promise((settled) => setTimeout(settled, 20));
  });
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toContain(
      "Filed DEMO-31. Left out: the spec of DEMO-31"
    );
  });
});

test("a filing that filed nothing says why and offers Try again, which files the words again", async () => {
  const refused = "possible duplicate of DEMO-7";
  const { sent } = show(
    changeRun({
      line: "file",
      plan: changePlan(
        [
          planRow(0, {
            after: { title: "Write down the sextant rota" },
            class: "create_plain",
            issue: undefined,
            item: "DEMO",
            reason: refused,
            state: "failed",
          }),
        ],
        { state: "done" }
      ),
      state: "failed",
      words: WORDS,
    })
  );
  const shown = await notice();
  expect(shown.getAttribute("data-filing")).toBe("failed");
  expect(shown.textContent).toContain(`Dispatch filed no issue: ${refused}`);
  act(() => screen.getByRole("button", { name: "Try again" }).click());
  await waitFor(() => {
    expect(sent.filter((one) => one.path === "/api/v2/going-runs")).toHaveLength(1);
  });
  expect(sent.find((one) => one.path === "/api/v2/going-runs")?.body).toMatchObject({
    kind: "new_issue",
    line: "file",
    words: WORDS,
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
        reason: "possible duplicate of DEMO-7",
        state: "failed",
      }),
    ],
    { state: "done" }
  ),
  state: "failed",
  words: WORDS,
});

test("a notice that filed nothing takes Tab at Try again and then Hide this notice, and Enter on Hide this notice takes the notice away and forgets the filing", async () => {
  show(filedNothing);
  await notice();
  const user = userEvent.setup();
  const order: (string | undefined)[] = [];
  for (let step = 0; step < 2; step += 1) {
    await user.tab();
    const focused = document.activeElement;
    order.push(focused?.getAttribute("aria-label") ?? focused?.textContent?.trim());
  }
  expect(order).toEqual(["Try again", "Hide this notice"]);
  await user.keyboard("{Enter}");
  await waitFor(() => {
    expect(screen.queryByTestId("going-filing")).toBeNull();
  });
  expect(keptFiling()).toBeUndefined();
});

test("Enter on Hide this notice gives the focus back to where the person was before the notice", async () => {
  const before = document.body.insertBefore(
    document.createElement("button"),
    document.body.firstChild
  );
  before.textContent = "Elsewhere";
  try {
    show(filedNothing);
    await notice();
    const user = userEvent.setup();
    act(() => before.focus());
    await user.tab();
    await user.tab();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Hide this notice" }));
    await user.keyboard("{Enter}");
    await waitFor(() => {
      expect(screen.queryByTestId("going-filing")).toBeNull();
    });
    expect(document.activeElement).toBe(before);
  } finally {
    before.remove();
  }
});

test("a Try again whose answer is lost says the issue may have been made, and the next Try again sends the same key", async () => {
  let answers = 0;
  let release: () => void = () => undefined;
  const { sent } = show(filedNothing, false, true, () => {
    answers += 1;
    if (answers === 1) return Promise.reject(new TypeError("the connection was lost"));
    return new Promise((resolve) => {
      release = () => resolve({ ...changeRun({ id: "run-2", line: "file" }) });
    });
  });
  await notice();
  await act(async () => screen.getByRole("button", { name: "Try again" }).click());
  expect(screen.getByTestId("going-filing").textContent).toContain("The issue may have been made");
  await act(async () => {
    screen.getByRole("button", { name: "Try again" }).click();
    screen.getByRole("button", { name: "Try again" }).click();
  });
  const starts = sent.filter((one) => one.path === "/api/v2/going-runs");
  expect(starts).toHaveLength(2);
  const [first, second] = starts;
  expect(first?.key).toBeString();
  expect(second?.key).toBe(first?.key);
  await act(async () => release());
});

test("a Try again whose answer is lost keeps its key through a later refusal, so the next Try again files no second issue", async () => {
  let answers = 0;
  const { sent } = show(filedNothing, false, true, () => {
    answers += 1;
    if (answers === 1) return Promise.reject(new TypeError("the connection was lost"));
    if (answers === 2) {
      return Promise.reject(
        new ApiError(401, { code: "AUTH_NO_IDENTITY", error: "sign in again" })
      );
    }
    return Promise.resolve({ ...changeRun({ id: "run-2", line: "file" }) });
  });
  await notice();
  for (let press = 0; press < 3; press += 1) {
    await act(async () => screen.getByRole("button", { name: "Try again" }).click());
  }
  const starts = sent.filter((one) => one.path === "/api/v2/going-runs");
  expect(starts).toHaveLength(3);
  const [first, second, third] = starts;
  expect(first?.key).toBeString();
  expect(second?.key, "a Try again after the lost answer").toBe(first?.key);
  expect(third?.key, "a Try again after the refusal that followed the lost answer").toBe(
    first?.key
  );
});

test("a Try again whose answer is lost keeps its key while the bar is open, and the next Try again sends that key", async () => {
  const user = userEvent.setup();
  let answers = 0;
  const { bar, sent } = show(filedNothing, false, true, () => {
    answers += 1;
    if (answers === 1) return Promise.reject(new TypeError("the connection was lost"));
    return Promise.resolve({ ...changeRun({ id: "run-2", line: "file" }) });
  });
  await notice();
  await user.click(screen.getByRole("button", { name: "Try again" }));
  await waitFor(() => {
    expect(screen.getByTestId("going-filing").textContent).toContain(
      "The issue may have been made"
    );
  });
  bar(true);
  expect(screen.queryByTestId("going-filing")).toBeNull();
  bar(false);
  expect((await notice()).textContent).toContain("The issue may have been made");
  await user.click(screen.getByRole("button", { name: "Try again" }));
  const starts = sent.filter((one) => one.path === "/api/v2/going-runs");
  expect(starts).toHaveLength(2);
  const [first, second] = starts;
  expect(first?.key).toBeString();
  expect(second?.key).toBe(first?.key);
});
