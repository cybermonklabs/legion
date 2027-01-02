import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { type Issue, MAX_ISSUE_ADVANCES } from "@legion/contracts";
import type { PrioritiesV2, PriorityRow } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock } from "../../__tests__/fake-clock";
import { expectWords } from "../../__tests__/held-press";
import { expectSaidUnderClosedDetails, InDetails, pressDetails } from "../../__tests__/in-details";
import { noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { textBoxes } from "../../__tests__/list-picks";
import { prioritiesAnswer } from "../../__tests__/priorities-answer";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { prioritiesQuery } from "../../api/queries";
import { NoTooltips } from "../issue-page/NoTooltips";
import { ANSWER_LINES, CONTROL_LABELS } from "../issue-page/page-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { IssuePriorityLine, savingPriorityTriggerName } from "./IssuePriorityLine";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function priority(id: string, title: string): PriorityRow {
  return {
    description: "",
    id,
    made_at: "2026-11-01T00:00:00Z",
    made_by: { id: "alice", kind: "user" },
    owner: "INFRA controller",
    rank: id,
    state: "live",
    title,
    work: {
      by_status: {},
      claimed: 0,
      closed_last_7_days: 0,
      newest_event_at: null,
      open_asks: 0,
    },
  };
}

const body = prioritiesAnswer([
  priority("evals-now", "Evals collecting data now"),
  priority("rocq-lean", "Rocq and Lean speed work restarted"),
  priority("oss-verify", "OSS Verify: curl, TLS and Rustls"),
]);

const REVISION = 41;

function renderLine(
  advances: Issue["advances"],
  closed = false,
  read: PrioritiesV2 = body,
  around: (line: ReactNode) => ReactNode = (line) => line
) {
  const listPriorities = spyOn(api, "listPriorities").mockResolvedValue(read);
  const patchIssue = answerIssuePatches();
  patchIssue.mockResolvedValue({} as never);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidations = spyOn(queryClient, "invalidateQueries");
  const line = (entries: Issue["advances"], revision: number) => (
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        {around(
          <IssuePriorityLine
            disabled={closed}
            issue={{ advances: entries, advances_revision: revision, key: "CORE-9" }}
          />
        )}
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(line(advances, REVISION));
  const q = within(view.container);
  return {
    ...view,
    invalidations,
    listPriorities,
    patchIssue,
    q,
    queryClient,
    picker: () => screen.findByRole("listbox", { name: "Priorities options" }),
    reread: (entries: Issue["advances"], revision: number) =>
      view.rerender(line(entries, revision)),
    trigger: () => q.getByRole("button", { name: "Edit priorities" }),
    unmountAll: () => {
      view.unmount();
      listPriorities.mockRestore();
      patchIssue.mockRestore();
    },
  };
}

function offered(listbox: HTMLElement): [string, string | null][] {
  return within(listbox)
    .getAllByRole("option")
    .map((option) => [
      (option.textContent ?? "").replace("✓", ""),
      option.getAttribute("aria-selected"),
    ]);
}

test("the line names the priority an issue advances, by its order and title, and links to its page", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "rocq-lean", inherited: false }]);
  try {
    const link = await view.q.findByRole("link", {
      name: "#2 Rocq and Lean speed work restarted",
    });
    expect(link).toHaveAttribute("href", "/priorities/rocq-lean");
    expect(link).toHaveTextContent("#2");
    expect(view.q.getByRole("group", { name: "Advances" })).toContainElement(link);
    expect(view.q.queryByRole("link", { name: /inherited/ })).toBeNull();
    await user.click(view.trigger());
    const listbox = await view.picker();
    expect(
      within(listbox).getByRole("option", { name: "#2 Rocq and Lean speed work restarted" })
    ).toHaveAttribute("aria-selected", "true");
  } finally {
    view.unmountAll();
  }
});

test("the line says that the priorities could not be loaded only once Dispatch refuses them, not when a later read gets no answer", async () => {
  const view = renderLine([{ id: "rocq-lean", inherited: false }]);
  const chip = () => view.q.queryByRole("link", { name: "#2 Rocq and Lean speed work restarted" });
  const readAgain = (error: Error) => {
    view.listPriorities.mockRejectedValue(error);
    return act(() => view.queryClient.refetchQueries({ queryKey: prioritiesQuery().queryKey }));
  };
  try {
    await waitFor(() => expect(chip()).toBeVisible());
    await readAgain(noAnswer());
    expect(chip()).toBeVisible();
    expect(view.q.queryByRole("alert")).toBeNull();

    await readAgain(refusal());
    expect(chip()).toBeNull();
    expect(view.q.getByRole("alert")).toHaveTextContent("Could not load the priorities.");
  } finally {
    view.unmountAll();
  }
});

test("a priority picked before Dispatch refuses the priorities stays in the open list, and can be taken back", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "rocq-lean", inherited: false }]);
  try {
    await user.click(await waitFor(() => view.trigger()));
    const listbox = await view.picker();
    await user.click(await within(listbox).findByRole("option", { name: /Evals collecting/ }));
    view.listPriorities.mockRejectedValue(refusal());
    await act(() => view.queryClient.refetchQueries({ queryKey: prioritiesQuery().queryKey }));
    expect(offered(await view.picker())).toEqual([
      ["rocq-lean", "true"],
      ["evals-now", "true"],
    ]);
    await user.click(within(await view.picker()).getByRole("option", { name: "evals-now" }));
    await user.keyboard("{Escape}");
    expect(view.patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmountAll();
  }
});

test("a priority an issue inherits says so in its chip's name and tooltip, and is not the child's to remove", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "oss-verify", inherited: true }]);
  try {
    const link = await view.q.findByRole("link", {
      name: "#3 OSS Verify: curl, TLS and Rustls, inherited",
    });
    expect(link).toHaveAttribute("href", "/priorities/oss-verify");
    expect(link).toHaveAttribute(
      "title",
      "OSS Verify: curl, TLS and Rustls, inherited from an issue above"
    );
    await user.click(view.trigger());
    const listbox = await view.picker();
    expect(offered(listbox)).toEqual([
      ["#1 Evals collecting data now", "false"],
      ["#2 Rocq and Lean speed work restarted", "false"],
    ]);
    await user.keyboard("{Escape}");
    expect(view.patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmountAll();
  }
});

test("an issue that advances none carries no line and no empty label, and reads no priority", async () => {
  const view = renderLine([]);
  try {
    expect(view.q.getByTestId("issue-advances")).not.toHaveTextContent("Advances");
    expect(view.q.queryByRole("link")).toBeNull();
    expect(view.trigger()).toHaveAttribute("aria-haspopup", "listbox");
    await waitFor(() => expect(view.listPriorities).not.toHaveBeenCalled());
  } finally {
    view.unmountAll();
  }
});

test("the picker adds a priority, writing the issue's own set as advances when it closes", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "evals-now", inherited: false }]);
  try {
    await user.click(view.trigger());
    await waitFor(() => expect(view.listPriorities).toHaveBeenCalledTimes(1));
    expect(await screen.findByRole("combobox", { name: "Priority to advance" })).toHaveFocus();
    const listbox = await view.picker();
    await waitFor(() =>
      expect(offered(listbox)).toEqual([
        ["#1 Evals collecting data now", "true"],
        ["#2 Rocq and Lean speed work restarted", "false"],
        ["#3 OSS Verify: curl, TLS and Rustls", "false"],
      ])
    );
    await user.click(
      within(listbox).getByRole("option", { name: "#2 Rocq and Lean speed work restarted" })
    );
    expect(view.patchIssue).not.toHaveBeenCalled();
    await user.click(view.trigger());
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    expect(view.patchIssue).toHaveBeenCalledWith(
      "CORE-9",
      { advances: ["evals-now", "rocq-lean"], advances_revision: REVISION },
      keyedAttempt
    );
  } finally {
    view.unmountAll();
  }
});

test("a remove writes the issue's own set without that priority, and leaves an inherited one alone", async () => {
  const user = userEvent.setup();
  const view = renderLine([
    { id: "evals-now", inherited: false },
    { id: "rocq-lean", inherited: false },
    { id: "oss-verify", inherited: true },
  ]);
  try {
    await view.q.findByRole("link", { name: "#1 Evals collecting data now" });
    await user.click(view.trigger());
    const listbox = await view.picker();
    expect(offered(listbox)).toEqual([
      ["#1 Evals collecting data now", "true"],
      ["#2 Rocq and Lean speed work restarted", "true"],
    ]);
    await user.click(within(listbox).getByRole("option", { name: "#1 Evals collecting data now" }));
    await user.keyboard("{Escape}");
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    expect(view.patchIssue).toHaveBeenCalledWith(
      "CORE-9",
      { advances: ["rocq-lean"], advances_revision: REVISION },
      keyedAttempt
    );
  } finally {
    view.unmountAll();
  }
});

test("a close that leaves the set as it was writes nothing", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "evals-now", inherited: false }]);
  try {
    await user.click(view.trigger());
    const listbox = await view.picker();
    const first = await within(listbox).findByRole("option", {
      name: "#1 Evals collecting data now",
    });
    await user.click(first);
    await user.click(first);
    await user.click(view.trigger());
    expect(screen.queryByRole("listbox", { name: "Priorities options" })).toBeNull();
    expect(view.patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmountAll();
  }
});

test("a remove carries the revision it was read at, and a stale one's refusal is shown", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "evals-now", inherited: false }]);
  const refusal =
    "advances revision 41 is not the revision this issue holds, 57: read the issue again and write the set you mean against 57";
  const answer = Promise.withResolvers<never>();
  view.patchIssue.mockReturnValue(answer.promise);
  try {
    await user.click(view.trigger());
    const listbox = await view.picker();
    await user.click(
      await within(listbox).findByRole("option", { name: "#1 Evals collecting data now" })
    );
    await user.click(view.trigger());
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    expect(view.patchIssue).toHaveBeenCalledWith(
      "CORE-9",
      { advances: [], advances_revision: REVISION },
      keyedAttempt
    );
    const saving = await view.q.findByRole("button", { name: "Saving priorities…" });
    expectWords(saving, { words: "Saving priorities…" });
    expect(saving).toHaveAttribute("aria-disabled", "true");
    expect(saving).toHaveFocus();
    await act(async () =>
      answer.reject(new ApiError(409, { code: "ADVANCES_REVISION", error: refusal }))
    );
    expectWords(saving, { name: "Edit priorities", words: "+" });
    expect((await view.q.findByRole("alert")).textContent).toBe(refusal);
    expect(writesOf(view.queryClient).rows()).toEqual([]);
    expect(view.invalidations).toHaveBeenCalledWith({ queryKey: ["issue"] });
  } finally {
    view.unmountAll();
  }
});

test("a close writes the revision the draft was drawn from, though the issue was read again while it was open", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "evals-now", inherited: false }]);
  try {
    await user.click(view.trigger());
    const listbox = await view.picker();
    await user.click(
      await within(listbox).findByRole("option", { name: "#2 Rocq and Lean speed work restarted" })
    );
    view.reread([{ id: "oss-verify", inherited: false }], 57);
    await user.click(view.trigger());
    await waitFor(() => expect(view.patchIssue).toHaveBeenCalledTimes(1));
    expect(view.patchIssue).toHaveBeenCalledWith(
      "CORE-9",
      { advances: ["evals-now", "rocq-lean"], advances_revision: REVISION },
      keyedAttempt
    );
  } finally {
    view.unmountAll();
  }
});

test("a tick past the most priorities an issue advances is refused in the picker and written nowhere", async () => {
  const user = userEvent.setup();
  const many = prioritiesAnswer(
    Array.from({ length: MAX_ISSUE_ADVANCES + 1 }, (_, index) =>
      priority(`p-${index + 1}`, `Priority ${index + 1}`)
    )
  );
  const own = Array.from({ length: MAX_ISSUE_ADVANCES }, (_, index) => ({
    id: `p-${index + 1}`,
    inherited: false,
  }));
  const view = renderLine(own, false, many);
  try {
    await user.click(view.trigger());
    const listbox = await view.picker();
    const last = `#${MAX_ISSUE_ADVANCES + 1} Priority ${MAX_ISSUE_ADVANCES + 1}`;
    await user.click(await within(listbox).findByRole("option", { name: last }));
    expect(within(listbox).getByRole("option", { name: last })).toHaveAttribute(
      "aria-selected",
      "false"
    );
    await screen.findByText(`An issue advances at most ${MAX_ISSUE_ADVANCES} priorities.`);
    await user.click(view.trigger());
    expect(view.patchIssue).not.toHaveBeenCalled();
  } finally {
    view.unmountAll();
  }
});

// If this test fails because it is brittle, delete it.
test.each(lateEndings)(
  "a write %s says it may have been saved, not that it failed",
  async (_ending, { end, stopped }) => {
    const user = userEvent.setup();
    const view = renderLine(
      [{ id: "evals-now", inherited: false }],
      undefined,
      undefined,
      (line) => <InDetails label="Advances">{line}</InDetails>
    );
    view.patchIssue.mockRejectedValue(
      new NetworkError("/api/v1/issues/CORE-9", new TypeError("Failed to fetch"))
    );
    try {
      act(() => {
        view.queryClient.setQueryData(["whoami"], {
          event_head: "0",
          kind: "user",
          login: "alice",
        });
      });
      pressDetails(true);
      await user.click(view.trigger());
      const listbox = await view.picker();
      await user.click(
        await within(listbox).findByRole("option", { name: "#1 Evals collecting data now" })
      );
      jest.useFakeTimers();
      await userOnFakeClock().keyboard("{Escape}");
      await end(view.queryClient, view.patchIssue);
      const words = stoppedWriteNote("what this issue advances", "saved", {
        anew: "It is read again, and adding or removing a priority sends a new write.",
        stopped,
      });
      expect(view.q.getByRole("alert").textContent).toBe(words);
      expectSaidUnderClosedDetails("Advances", words, stopped);
    } finally {
      realClock();
      view.unmountAll();
      view.queryClient.clear();
    }
  }
);

test("a closed issue reads its priorities and writes none of them", async () => {
  const view = renderLine([{ id: "rocq-lean", inherited: false }], true);
  try {
    await view.q.findByRole("link", { name: "#2 Rocq and Lean speed work restarted" });
    expect(view.trigger()).toBeDisabled();
  } finally {
    view.unmountAll();
  }
});
test("the priorities picker holds a text box that narrows the priorities", async () => {
  const user = userEvent.setup();
  const view = renderLine([{ id: "evals-now", inherited: false }]);
  try {
    const before = new Set(textBoxes());
    await user.click(view.trigger());
    const listbox = await view.picker();
    await waitFor(() =>
      expect(within(listbox).queryAllByRole("option", { name: /OSS Verify\b/ })).toHaveLength(1)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the priorities picker holds no text box of its own").toHaveLength(1);
    await user.type(own[0] as HTMLElement, "oss");
    await waitFor(() =>
      expect(
        within(listbox).queryAllByRole("option", { name: /Evals collecting data now$/ }),
        `"oss" leaves #1 in the priorities picker`
      ).toHaveLength(0)
    );
    expect(
      within(listbox).queryAllByRole("option", { name: /Rocq and Lean speed work restarted$/ }),
      `"oss" leaves #2 in the priorities picker`
    ).toHaveLength(0);
    expect(within(listbox).getAllByRole("option", { name: /OSS Verify\b/ })).toHaveLength(1);
  } finally {
    view.unmountAll();
  }
});

test.each([
  ["advancing one", [{ id: "evals-now", inherited: false }], "+", "Edit priorities", "reread"],
  ["advancing none", [], CONTROL_LABELS.add_priority, "Add a priority to CORE-9", "write"],
] as const)(
  "inside NoTooltips the held trigger of a line %s says it saves the priorities, and is named by those words",
  async (_case, advances, drawn, name, held) => {
    const user = userEvent.setup();
    const answered = Promise.withResolvers<void>();
    const listPriorities = spyOn(api, "listPriorities").mockResolvedValue(body);
    const patchIssue = answerIssuePatches().mockResolvedValue({} as never);
    if (held === "reread") {
      listPriorities.mockResolvedValueOnce(body).mockImplementationOnce(async () => {
        await answered.promise;
        return body;
      });
    } else {
      patchIssue.mockImplementation(async () => {
        await answered.promise;
        return {} as never;
      });
    }
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <NoTooltips>
            <IssuePriorityLine
              disabled={false}
              inRow
              issue={{ advances: [...advances], advances_revision: REVISION, key: "CORE-9" }}
            />
          </NoTooltips>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const q = within(view.container);
    const savingName = savingPriorityTriggerName("CORE-9", { ANSWER_LINES, CONTROL_LABELS });
    const read = (named: string) => {
      const trigger = q.getByRole<HTMLButtonElement>("button", { name: named });
      return {
        ariaDisabled: trigger.getAttribute("aria-disabled"),
        disabled: trigger.disabled,
        text: trigger.textContent,
      };
    };
    try {
      expect(read(name)).toEqual({ ariaDisabled: null, disabled: false, text: drawn });
      await user.click(q.getByRole("button", { name }));
      const listbox = await screen.findByRole("listbox", { name: "Priorities options" });
      await user.click(
        await within(listbox).findByRole("option", {
          name: "#2 Rocq and Lean speed work restarted",
        })
      );
      await user.click(q.getByRole("button", { name }));
      await waitFor(() => expect(patchIssue).toHaveBeenCalledTimes(1));
      if (held === "reread") await waitFor(() => expect(listPriorities).toHaveBeenCalledTimes(2));

      expect(savingName).toBe("Saving priorities of CORE-9");
      await waitFor(() => expect(q.queryByRole("button", { name: savingName })).not.toBeNull());
      expect(read(savingName)).toEqual({
        ariaDisabled: "true",
        disabled: false,
        text: ANSWER_LINES.saving_priorities,
      });
      await user.click(q.getByRole("button", { name: savingName }));
      expect(screen.queryAllByRole("listbox", { name: "Priorities options" })).toHaveLength(0);

      await act(async () => answered.resolve());
      await waitFor(() => expect(q.queryByRole("button", { name })).not.toBeNull());
      expect(read(name)).toEqual({ ariaDisabled: null, disabled: false, text: drawn });
    } finally {
      view.unmount();
      queryClient.clear();
      listPriorities.mockRestore();
      patchIssue.mockRestore();
    }
  }
);
