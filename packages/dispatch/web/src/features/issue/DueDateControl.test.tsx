import { expect, jest, mock, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";

import { realClock } from "../../__tests__/fake-clock";
import { COMPOSING, KEY_CODE_229, pressInputMethodKey } from "../../__tests__/input-method-keys";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, NetworkError } from "../../api/client";
import type { Issue, IssueDetails } from "../../api/types";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { narrowIssue, patchAnswer } from "../issue-page/issue-fixtures";
import { NoTooltips } from "../issue-page/NoTooltips";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { issue as marginIssue } from "../margin/margin-fixture";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/write-store";
import { DueDateControl, dueDateControlName, dueDateTextControlName } from "./DueDateControl";
import { DUE_DATE_REFUSAL_WORDS } from "./due-date-words";
import {
  HeaderDetails,
  HeaderDetailsPanel,
  HeaderDetailsRow,
  HeaderDetailsRows,
  HeaderDetailsToggle,
} from "./HeaderDetails";

const KEY = "CORE-1";
const HELD = "2026-12-03";
const detailKey = ["issue", KEY] as const;

type Layout = "today" | "page";

const BOTH: readonly (readonly [string, Layout])[] = [
  ["today's page", "today"],
  ["the new page", "page"],
];

function Host({ layout, read }: { layout: Layout; read: () => Promise<IssueDetails> }): ReactNode {
  const cached = useQuery({
    queryFn: read,
    queryKey: detailKey,
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (cached.data === undefined) return null;
  const control = (
    <DueDateControl
      disabled={cached.data.closed_at !== null}
      dueDate={cached.data.due_date}
      inRow={layout === "page"}
      issueKey={cached.data.key}
    />
  );
  return (
    <>
      {layout === "page" ? <NoTooltips>{control}</NoTooltips> : control}
      <button type="button">Elsewhere</button>
    </>
  );
}

function renderControl(
  layout: Layout,
  start: Partial<IssueDetails> = {},
  { inHeaderDetails = false }: { inHeaderDetails?: boolean } = {}
) {
  let held: IssueDetails = { ...marginIssue, last_seq: 10, ...start };
  const read = mock(async (): Promise<IssueDetails> => held);
  const store = (changes: Partial<IssueDetails>): Issue => {
    held = { ...held, ...changes, last_seq: held.last_seq + 1 };
    return narrowIssue(held);
  };
  const patchIssue = answerIssuePatches().mockImplementation(async (_key, input) => {
    const answer = patchAnswer({ ...held, last_seq: held.last_seq + 1 }, input);
    held = { ...held, ...answer };
    return answer;
  });
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(detailKey, held);
  const host = <Host layout={layout} read={read} />;
  const view = render(
    <QueryClientProvider client={client}>
      {inHeaderDetails ? (
        <HeaderDetails>
          <HeaderDetailsToggle />
          <HeaderDetailsPanel>
            <HeaderDetailsRows>
              <HeaderDetailsRow id="due-date" label="Due date">
                {host}
              </HeaderDetailsRow>
            </HeaderDetailsRows>
          </HeaderDetailsPanel>
        </HeaderDetails>
      ) : (
        host
      )}
    </QueryClientProvider>
  );
  return {
    client,
    draw: (changes: Partial<IssueDetails>) => {
      store(changes);
      act(() => {
        client.setQueryData(detailKey, held);
      });
    },
    patchIssue,
    read,
    store,
    unmount: () => {
      view.unmount();
      patchIssue.mockRestore();
    },
    user: userEvent.setup(),
  };
}

function box(): HTMLInputElement {
  return screen.getByLabelText(dueDateControlName(KEY)) as HTMLInputElement;
}

function queryBox(): HTMLElement | null {
  return screen.queryByLabelText(dueDateControlName(KEY));
}

function textControl(day: string | null): HTMLElement {
  return screen.getByRole("button", {
    name: dueDateTextControlName(KEY, { dueDate: day, words: { CONTROL_LABELS } }),
  });
}

function clearControl(): HTMLElement {
  return screen.getByRole("button", { name: `Clear the due date of ${KEY}` });
}

async function openBox(user: UserEvent, layout: Layout, day: string | null): Promise<void> {
  if (layout === "page") {
    await user.click(textControl(day));
    expect(document.activeElement, "the row's text drew no box with the focus in it").toBe(box());
  } else {
    await user.click(box());
  }
}

async function enterDay(user: UserEvent, day: string): Promise<void> {
  await user.keyboard("{Control>}a{/Control}");
  await user.paste(day);
}

async function leave(user: UserEvent): Promise<void> {
  await user.click(screen.getByRole("button", { name: "Elsewhere" }));
}

function expectDrawn(layout: Layout, day: string | null): void {
  if (layout === "today") {
    expect(box().value).toBe(day ?? "");
    return;
  }
  expect(queryBox(), "the row still draws its box").toBeNull();
  expect(textControl(day)).toHaveTextContent(day ?? CONTROL_LABELS.none);
}

async function settleWrites(): Promise<void> {
  for (let turn = 0; turn < 5; turn += 1) {
    await act(async () => {
      const { promise, resolve } = Promise.withResolvers<void>();
      setTimeout(resolve, 0);
      await promise;
    });
  }
}

function bodies(patchIssue: {
  readonly mock: { readonly calls: readonly unknown[][] };
}): unknown[] {
  return patchIssue.mock.calls.map((call) => call[1]);
}

test.each(BOTH)(
  "on %s, a day typed into an empty box and written with Enter is one PATCH, drawn from the press on and once it lands",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: null });
    const save = Promise.withResolvers<Issue>();
    view.patchIssue.mockImplementationOnce(() => save.promise);
    try {
      await openBox(view.user, layout, null);
      await enterDay(view.user, "2026-12-10");
      expect(view.patchIssue).not.toHaveBeenCalled();
      await view.user.keyboard("{Enter}");
      await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
      expect(view.patchIssue).toHaveBeenCalledWith(KEY, { due_date: "2026-12-10" }, keyedAttempt);
      expect(box().value).toBe("2026-12-10");
      await act(async () => {
        save.resolve(view.store({ due_date: "2026-12-10" }));
        await save.promise;
      });
      await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
      await waitFor(() => expectDrawn(layout, "2026-12-10"));
      expect(view.patchIssue).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
    }
  }
);

test.each(BOTH)(
  "on %s, a year typed digit by digit sends nothing while it is typed, and leaving the box sends the whole day once",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: null });
    try {
      await openBox(view.user, layout, null);
      for (const day of ["0002-12-10", "0020-12-10", "0202-12-10", "2026-12-10"]) {
        await enterDay(view.user, day);
        expect(box().value).toBe(day);
      }
      await settleWrites();
      expect(
        view.patchIssue,
        "a change of the box was sent before it was left"
      ).not.toHaveBeenCalled();
      await leave(view.user);
      await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
      expect(bodies(view.patchIssue)).toEqual([{ due_date: "2026-12-10" }]);
      await waitFor(() => expectDrawn(layout, "2026-12-10"));
    } finally {
      view.unmount();
    }
  }
);

test.each(BOTH)(
  "on %s, another day typed over the issue's and left is one PATCH of it",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      await openBox(view.user, layout, HELD);
      expect(box().value).toBe(HELD);
      await enterDay(view.user, "2026-12-10");
      await leave(view.user);
      await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
      expect(bodies(view.patchIssue)).toEqual([{ due_date: "2026-12-10" }]);
      expect(view.patchIssue).toHaveBeenCalledWith(KEY, { due_date: "2026-12-10" }, keyedAttempt);
      await waitFor(() => expectDrawn(layout, "2026-12-10"));
    } finally {
      view.unmount();
    }
  }
);

test.each(BOTH)(
  "on %s, the clear control is one PATCH of null, and once it lands the issue draws no day",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      if (layout === "page") await openBox(view.user, layout, HELD);
      await view.user.click(clearControl());
      await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
      expect(bodies(view.patchIssue)).toEqual([{ due_date: null }]);
      await waitFor(() => expectDrawn(layout, null));
      expect(screen.queryByRole("button", { name: `Clear the due date of ${KEY}` })).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

test.each(BOTH)("on %s, an emptied box left is one PATCH of null", async (_page, layout) => {
  const view = renderControl(layout, { due_date: HELD });
  try {
    await openBox(view.user, layout, HELD);
    await view.user.clear(box());
    expect(box().value).toBe("");
    await leave(view.user);
    await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
    expect(bodies(view.patchIssue)).toEqual([{ due_date: null }]);
    await waitFor(() => expectDrawn(layout, null));
  } finally {
    view.unmount();
  }
});

test.each(BOTH)(
  "on %s, Escape puts the issue's day back over a draft and sends nothing",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      await openBox(view.user, layout, HELD);
      await enterDay(view.user, "2026-12-10");
      await view.user.keyboard("{Escape}");
      if (layout === "page") {
        expectDrawn(layout, HELD);
        expect(document.activeElement).toBe(textControl(HELD));
      } else {
        expect(box().value).toBe(HELD);
        await leave(view.user);
      }
      await settleWrites();
      expect(view.patchIssue).not.toHaveBeenCalled();
      expect(writesOf(view.client).rows()).toEqual([]);
    } finally {
      view.unmount();
    }
  }
);

test.each(
  BOTH.flatMap(([page, layout]) =>
    (["Enter", "Escape"] as const).flatMap((key) =>
      (
        [
          ["isComposing", COMPOSING],
          ["keyCode 229", KEY_CODE_229],
        ] as const
      ).map(([mark, form]) => [page, key, mark, layout, form] as const)
    )
  )
)(
  "on %s, an %s that ends a composition, marked by %s, keeps the draft and sends nothing, and a plain one acts",
  async (_page, key, _mark, layout, form) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      await openBox(view.user, layout, HELD);
      await enterDay(view.user, "2026-12-10");
      pressInputMethodKey(box(), key, form);
      expect(box().value).toBe("2026-12-10");
      expect(document.activeElement).toBe(box());
      await settleWrites();
      expect(view.patchIssue).not.toHaveBeenCalled();
      expect(writesOf(view.client).rows()).toEqual([]);

      await view.user.keyboard(`{${key}}`);
      if (key === "Enter") {
        await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
        expect(bodies(view.patchIssue)).toEqual([{ due_date: "2026-12-10" }]);
        return;
      }
      if (layout === "page") {
        expectDrawn(layout, HELD);
      } else {
        expect(box().value).toBe(HELD);
        await leave(view.user);
      }
      await settleWrites();
      expect(view.patchIssue).not.toHaveBeenCalled();
    } finally {
      view.unmount();
    }
  }
);

test.each(BOTH)(
  "on %s, leaving the box with the issue's own day in it sends nothing",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      await openBox(view.user, layout, HELD);
      await enterDay(view.user, "2026-12-10");
      await enterDay(view.user, HELD);
      await leave(view.user);
      await settleWrites();
      expect(view.patchIssue).not.toHaveBeenCalled();
      expect(writesOf(view.client).rows()).toEqual([]);
      expectDrawn(layout, HELD);
    } finally {
      view.unmount();
    }
  }
);

test("a day picked while the one before it still waits to be sent takes it out: one request carries the newest", async () => {
  const view = renderControl("today", { due_date: HELD });
  const first = Promise.withResolvers<Issue>();
  view.patchIssue.mockImplementationOnce(() => first.promise);
  const writes = writesOf(view.client);
  try {
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    await enterDay(view.user, "2026-12-17");
    await view.user.keyboard("{Enter}");
    await enterDay(view.user, "2026-12-24");
    await view.user.keyboard("{Enter}");
    await waitFor(() =>
      expect(writes.rows().map((row) => [writes.requestOf(row.id)?.body, row.status])).toEqual([
        [{ due_date: "2026-12-10" }, "sending"],
        [{ due_date: "2026-12-24" }, "queued"],
      ])
    );
    expect(box().value).toBe("2026-12-24");
    await act(async () => {
      first.resolve(view.store({ due_date: "2026-12-10" }));
      await first.promise;
    });
    await waitFor(() => expect(writes.rows()).toEqual([]));
    expect(bodies(view.patchIssue)).toEqual([
      { due_date: "2026-12-10" },
      { due_date: "2026-12-24" },
    ]);
    await waitFor(() => expect(box().value).toBe("2026-12-24"));
  } finally {
    view.unmount();
  }
});

test("a day Dispatch refuses with DUE_DATE_INPUT puts back the day it confirmed and says the pages' sentence, with no Retry", async () => {
  const view = renderControl("today", { due_date: HELD });
  const reason = 'due_date must be a day written YYYY-MM-DD (got "2026-12-10")';
  view.patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(400, { code: "DUE_DATE_INPUT", error: reason }))
  );
  try {
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    const alert = await screen.findByRole("alert");
    expect(alert.textContent).toBe(DUE_DATE_REFUSAL_WORDS.input);
    expect(alert.textContent, "the line says Dispatch's words for its code").not.toContain(
      "due_date"
    );
    expect(within(alert).queryByRole("button", { name: "Retry" })).toBeNull();
    expect(box().value).toBe(HELD);
    expect(view.patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    view.unmount();
  }
});

test("a day the box saves as it is left, after a refusal with no Retry, shows no line while its save is out", async () => {
  const view = renderControl("today", { due_date: HELD });
  view.patchIssue
    .mockImplementationOnce(() =>
      Promise.reject(new ApiError(400, { code: "DUE_DATE_INPUT", error: "no such day" }))
    )
    .mockImplementationOnce(() => Promise.withResolvers<Issue>().promise);
  try {
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    await screen.findByRole("alert");
    await enterDay(view.user, "2026-12-11");
    await leave(view.user);
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(2));
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("a day Dispatch refuses for another reason says Dispatch's words, with a Retry that sends the same day again", async () => {
  const view = renderControl("today", { due_date: HELD });
  const reason = "the issue could not be updated";
  view.patchIssue.mockImplementationOnce(() =>
    Promise.reject(new ApiError(409, { code: "REVISION_CONFLICT", error: reason }))
  );
  try {
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(reason);
    expect(box().value).toBe(HELD);
    await view.user.click(within(alert).getByRole("button", { name: "Retry" }));
    await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
    expect(bodies(view.patchIssue)).toEqual([
      { due_date: "2026-12-10" },
      { due_date: "2026-12-10" },
    ]);
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
    await waitFor(() => expect(box().value).toBe("2026-12-10"));
  } finally {
    view.unmount();
  }
});

test("a day whose save the reader stopped says what the stopped save may have done, naming the due date", async () => {
  const view = renderControl("today", { due_date: HELD });
  view.patchIssue.mockRejectedValue(
    new NetworkError("/api/v1/issues/CORE-1", new TypeError("Failed to fetch"))
  );
  try {
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    jest.useFakeTimers();
    await userOnFakeClock().keyboard("{Enter}");
    await stopTheLateWrite(view.client);
    const alert = screen.getByRole("alert");
    expect(
      within(alert).getByText(
        stoppedWriteNote(`the due date of ${KEY}`, "saved", {
          method: "PATCH",
          stopped: new SendStoppedError(),
        })
      )
    ).toBeInTheDocument();
  } finally {
    realClock();
    view.unmount();
  }
});

test("a day another writer sets draws on the new page's row, and sends nothing", async () => {
  const view = renderControl("page", { due_date: HELD });
  try {
    expectDrawn("page", HELD);
    view.draw({ due_date: "2026-12-10" });
    expectDrawn("page", "2026-12-10");
    await settleWrites();
    expect(view.patchIssue).not.toHaveBeenCalled();
    expect(writesOf(view.client).rows()).toEqual([]);
  } finally {
    view.unmount();
  }
});

test.each(BOTH)(
  "on %s, a closed issue's due date takes no write, and a refusal of one offers no Retry",
  async (_page, layout) => {
    const closedAt = "2026-11-30T00:00:00Z";
    const closed = renderControl(layout, { closed_at: closedAt, due_date: HELD });
    try {
      if (layout === "today") {
        expect(box()).toBeDisabled();
        expect(clearControl()).toHaveAttribute("aria-disabled", "true");
        expect(clearControl()).toHaveAttribute("tabindex", "-1");
        expect(clearControl()).toHaveAccessibleDescription(
          "This issue is closed. Reopen it to change the due date."
        );
        await closed.user.click(clearControl());
        expect(closed.patchIssue).not.toHaveBeenCalled();
        expect(box().value).toBe(HELD);
      } else {
        expect(queryBox()).toBeNull();
        expect(screen.queryByRole("button", { name: /Due date of CORE-1$/ })).toBeNull();
        expect(screen.getByText(HELD)).toBeInTheDocument();
      }
    } finally {
      closed.unmount();
    }
    if (layout === "page") {
      const none = renderControl(layout, { closed_at: closedAt, due_date: null });
      try {
        expect(queryBox()).toBeNull();
        expect(screen.queryByRole("button", { name: /Due date of CORE-1$/ })).toBeNull();
        expect(screen.getByText(CONTROL_LABELS.none)).toBeInTheDocument();
      } finally {
        none.unmount();
      }
    }

    const view = renderControl(layout, { due_date: HELD });
    const save = Promise.withResolvers<Issue>();
    view.patchIssue.mockImplementationOnce(() => save.promise);
    const reason = "CORE-1 is closed; reopen it first";
    try {
      await openBox(view.user, layout, HELD);
      await enterDay(view.user, "2026-12-10");
      await view.user.keyboard("{Enter}");
      await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
      view.draw({ closed_at: closedAt });
      await act(async () => {
        save.reject(new ApiError(409, { code: "ISSUE_CLOSED", error: reason }));
        await save.promise.catch(() => undefined);
      });
      const alert = await screen.findByRole("alert");
      expect(alert).toHaveTextContent(reason);
      expect(within(alert).queryByRole("button", { name: "Retry" })).toBeNull();
    } finally {
      view.unmount();
    }
  }
);

test("a day refused with DUE_DATE_INPUT in today's Details is said under the header while Details is closed", async () => {
  const view = renderControl("today", { due_date: HELD }, { inHeaderDetails: true });
  const save = Promise.withResolvers<Issue>();
  view.patchIssue.mockImplementationOnce(() => save.promise);
  try {
    const details = screen.getByRole("button", { name: "Details" });
    if (details.getAttribute("aria-expanded") !== "true") await view.user.click(details);
    await openBox(view.user, "today", HELD);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    await view.user.click(details);
    expect(details).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByTestId("issue-details-refusals")).toBeNull();
    await act(async () => {
      save.reject(new ApiError(400, { code: "DUE_DATE_INPUT", error: "due_date is no day" }));
      await save.promise.catch(() => undefined);
    });
    const refusals = await screen.findByTestId("issue-details-refusals");
    expect(refusals.textContent).toBe(`Due date: ${DUE_DATE_REFUSAL_WORDS.input}`);
  } finally {
    view.unmount();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "issue.details"));
  }
});

test("a day answered by a Dispatch that predates due dates draws what the read after the landing answers", async () => {
  const view = renderControl("today", { due_date: null });
  const { due_date: _gone, ...older } = marginIssue;
  const predating = { ...older, last_seq: 11 } as IssueDetails;
  view.patchIssue.mockImplementation(async () => narrowIssue({ ...predating, last_seq: 12 }));
  view.read.mockImplementation(async () => ({ ...predating, last_seq: 12 }));
  try {
    await openBox(view.user, "today", null);
    await enterDay(view.user, "2026-12-10");
    await view.user.keyboard("{Enter}");
    await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
    await waitFor(() => expect(view.read).toHaveBeenCalled());
    await waitFor(() => expect(box().value).toBe(""));
    expect(screen.queryByRole("button", { name: `Clear the due date of ${KEY}` })).toBeNull();
    expect(screen.queryByRole("alert")).toBeNull();
    expect(bodies(view.patchIssue)).toEqual([{ due_date: "2026-12-10" }]);
  } finally {
    view.unmount();
  }
});

test.each(BOTH)(
  "on %s, a draft stays as typed while another writer moves the day; Escape then draws that day, and Enter writes the draft",
  async (_page, layout) => {
    const view = renderControl(layout, { due_date: HELD });
    try {
      await openBox(view.user, layout, HELD);
      await enterDay(view.user, "2026-12-10");
      view.draw({ due_date: "2026-12-17" });
      expect(box().value).toBe("2026-12-10");
      await settleWrites();
      expect(view.patchIssue).not.toHaveBeenCalled();
      await view.user.keyboard("{Escape}");
      if (layout === "page") {
        expectDrawn(layout, "2026-12-17");
      } else {
        expect(box().value).toBe("2026-12-17");
      }

      await openBox(view.user, layout, "2026-12-17");
      await enterDay(view.user, "2026-12-10");
      view.draw({ due_date: "2026-12-24" });
      expect(box().value).toBe("2026-12-10");
      await view.user.keyboard("{Enter}");
      await waitFor(() => expect(writesOf(view.client).rows()).toEqual([]));
      expect(bodies(view.patchIssue)).toEqual([{ due_date: "2026-12-10" }]);
      await waitFor(() => expectDrawn(layout, "2026-12-10"));
    } finally {
      view.unmount();
    }
  }
);
