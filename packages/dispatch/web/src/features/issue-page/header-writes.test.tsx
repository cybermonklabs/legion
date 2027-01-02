import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { emulateChromiumFocusFixup } from "../../__tests__/chromium-focus-fixup";
import { type HeldNotifications, holdNotifications } from "../../__tests__/commits";
import { realClock } from "../../__tests__/fake-clock";
import { elementPaint, elementTimingObserver } from "../../__tests__/first-screen-timing";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { pickIn } from "../../__tests__/issue-picks";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import { issueQuery, userStateQuery } from "../../api/queries";
import type {
  Issue,
  IssueDetails,
  StatusChangeAnswer,
  UserIssueState,
  UserState,
} from "../../api/types";
import { resetFirstLoads, startFirstLoad } from "../../lib/first-load";
import * as rum from "../../lib/rum";
import { TIMING_MARK } from "../../lib/timing-contract";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
} from "../issue/parent-status/status-change-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { FIRST_BACKOFF_MS } from "../writes/keyed-write";
import { renderIssueHeader } from "./header-render-fixture";
import { patchAnswer } from "./issue-fixtures";
import { issueDetails } from "./issue-read-fixtures";
import { CONTROL_LABELS } from "./page-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const issue: IssueDetails = {
  ...issueDetails(),
  artifacts: [],
  key: "CORE-1",
  primary_artifact_id: "",
  status: "in_progress",
  title: "Review the spec",
};

const closedIssue: IssueDetails = { ...issue, closed_at: issue.updated_at, status: "done" };

const PAGE_TEXT = "The issue's description";

test.each([
  [409, "ISSUE_CHECKS_NOT_PASSING", "The deployment check did not pass."],
  [409, "ISSUE_CLOSE_BASIS_CHANGED", "The issue's close basis changed. Try again."],
  [503, "ISSUE_CHECKS_UNREADABLE", "Dispatch could not read the deployment check."],
] as const)(
  "a close refused with %i %s shows the server's message in Pending changes and leaves the issue open",
  async (status, code, message) => {
    const network = globalThis.fetch;
    const patches: { body: unknown; key: string | null }[] = [];
    const fetched = spyOn(globalThis, "fetch").mockImplementation((async (input, init) => {
      if (String(input) === "/api/v1/issues/CORE-1" && init?.method === "PATCH") {
        patches.push({
          body: typeof init.body === "string" ? JSON.parse(init.body) : init.body,
          key: new Headers(init.headers).get("Idempotency-Key"),
        });
        return Response.json({ code, error: message }, { status });
      }
      return network(input, init);
    }) as typeof globalThis.fetch);
    jest.useFakeTimers();
    const user = userOnFakeClock();
    const header = renderIssueHeader(issue);
    try {
      const trigger = screen.getByRole("combobox", { name: "Status In progress" });
      const pressedAt = Date.now();
      await user.click(screen.getByRole("button", { name: CONTROL_LABELS.close_issue }));
      await waitFor(
        () => {
          const pending = screen.getByRole("region", { name: "Pending changes" });
          expect(
            within(pending).getByText(`Not saved: CORE-1 set to Done — ${message}`)
          ).toBeInTheDocument();
          expect(trigger).toHaveAccessibleName("Status In progress");
        },
        { timeout: FIRST_BACKOFF_MS / 2 }
      );
      expect(Date.now() - pressedAt).toBeLessThan(FIRST_BACKOFF_MS);
      expect(patches).toEqual([{ body: { status: "done" }, key: expect.any(String) }]);
      expect(header.client.getQueryData<IssueDetails>(issueQuery("CORE-1").queryKey)?.status).toBe(
        "in_progress"
      );
    } finally {
      header.unmount();
      realClock();
      fetched.mockRestore();
    }
  }
);

test("a pin Dispatch refuses is put back at once, before any read of the state comes back", async () => {
  const saving = Promise.withResolvers<UserIssueState>();
  const putIssueState = spyOn(api, "putIssueState").mockReturnValue(saving.promise);
  const header = renderIssueHeader(issue);
  const user = userEvent.setup();
  try {
    await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.pin_issue }));
    expect(
      await screen.findByRole("button", { name: CONTROL_LABELS.unpin_issue }),
      "the pin did not show at once"
    ).toBeInTheDocument();
    header.getMyState.mockImplementation(() => new Promise<UserState>(() => {}));
    await act(async () =>
      saving.reject(new ApiError(400, { code: "INVALID_INPUT", error: "refused" }))
    );
    expect(
      await screen.findByRole("button", { name: CONTROL_LABELS.pin_issue }),
      "the refused pin was not put back"
    ).toBeInTheDocument();
    expect(
      header.client.getQueryData<UserState>(userStateQuery().queryKey)?.[issue.key]?.pinned
    ).toBe(false);
  } finally {
    header.unmount();
    putIssueState.mockRestore();
  }
});

async function openTitleEditor(user: UserEvent): Promise<HTMLElement> {
  await user.click(await screen.findByRole("button", { name: CONTROL_LABELS.edit_title }));
  return screen.findByRole("textbox", { name: "Issue title" });
}

test("a click on the page's text saves the title and closes its editor, and the next key edits no title", async () => {
  const patches = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );
  const header = renderIssueHeader(issue, { children: <p>{PAGE_TEXT}</p> });
  const user = userEvent.setup();
  try {
    const editor = await openTitleEditor(user);
    await user.clear(editor);
    await user.keyboard("Renamed");
    await user.click(screen.getByText(PAGE_TEXT));
    await waitFor(() =>
      expect(patches).toHaveBeenCalledWith("CORE-1", { title: "Renamed" }, keyedAttempt)
    );
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    expect(screen.getByRole("heading", { level: 1, name: "Renamed" })).toBeInTheDocument();
    await user.keyboard("t");
    await afterFrameAndTasks();
    expect(screen.queryByRole("textbox", { name: "Issue title" })).not.toBeInTheDocument();
    expect(patches).toHaveBeenCalledTimes(1);
  } finally {
    header.unmount();
    patches.mockRestore();
  }
});

test("a title pasted on two lines at the end of the old one is saved as one line", async () => {
  const patches = answerIssuePatches().mockImplementation(async (_key, input) =>
    patchAnswer(issue, input)
  );
  const header = renderIssueHeader(issue);
  const user = userEvent.setup();
  try {
    const editor = await openTitleEditor(user);
    await user.keyboard("{End}");
    await user.paste(", part one\nand part two");
    const whole = `${issue.title}, part one and part two`;
    expect(editor).toHaveValue(whole);
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patches).toHaveBeenCalledWith("CORE-1", { title: whole }, keyedAttempt)
    );
  } finally {
    header.unmount();
    patches.mockRestore();
  }
});

test.each([
  ["Close issue", CONTROL_LABELS.close_issue, "done", issue],
  ["Reopen into Backlog", CONTROL_LABELS.reopen_into_backlog, "backlog", closedIssue],
] as const)(
  "%s keeps the focus while the status write runs",
  async (_case, name, status, shown) => {
    const save = Promise.withResolvers<Issue>();
    const patches = answerIssuePatches().mockReturnValue(save.promise);
    const header = renderIssueHeader(shown);
    const user = userEvent.setup();
    try {
      const button = await screen.findByRole("button", { name });
      await pressHeld(user, button, { name, sent: () => patches.mock.calls.length });
      expect(patches).toHaveBeenCalledWith("CORE-1", { status }, keyedAttempt);
    } finally {
      await act(async () => save.resolve(patchAnswer(shown, { status })));
      await waitFor(() => expect(header.client.isMutating()).toBe(0));
      header.unmount();
      patches.mockRestore();
    }
  }
);

test("the Status select keeps the focus while the status write runs", async () => {
  const save = Promise.withResolvers<Issue>();
  const patches = answerIssuePatches().mockReturnValue(save.promise);
  const header = renderIssueHeader(issue);
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  try {
    const status = () => screen.getByRole("combobox", { name: /^Status / });
    const trigger = await screen.findByRole("combobox", { name: "Status In progress" });
    await pickIn(user, status, "Todo");
    await waitFor(() =>
      expect(patches).toHaveBeenCalledWith("CORE-1", { status: "todo" }, keyedAttempt)
    );
    await afterFrameAndTasks();
    expect(status(), "the Status select was drawn anew while its write ran").toBe(trigger);
    expect(document.activeElement, "the Status select lost the focus to its write").toBe(trigger);
  } finally {
    stopFocusFixup();
    await act(async () => save.resolve(patchAnswer(issue, { status: "todo" })));
    await waitFor(() => expect(header.client.isMutating()).toBe(0));
    header.unmount();
    patches.mockRestore();
  }
});

function focusName(): string {
  const focused = document.activeElement;
  return (
    focused?.getAttribute("aria-label") ?? focused?.textContent ?? focused?.tagName ?? "nothing"
  );
}

test.each([
  [
    CONTROL_LABELS.close_issue,
    issue,
    { closed_at: issue.updated_at, status: "done" },
    CONTROL_LABELS.reopen_into_backlog,
  ],
  [
    CONTROL_LABELS.reopen_into_backlog,
    closedIssue,
    { closed_at: null, status: "backlog" },
    CONTROL_LABELS.close_issue,
  ],
] as const)(
  "%s, landed as already made, hands the focus on once the read after it draws the change",
  async (name, shown, change, next) => {
    const saved = Promise.withResolvers<Issue>();
    const read = Promise.withResolvers<IssueDetails>();
    const landed: IssueDetails = { ...shown, ...change, last_seq: 2 };
    const patches = answerIssuePatches().mockReturnValue(saved.promise);
    const header = renderIssueHeader(shown);
    header.getIssue.mockReturnValue(read.promise);
    const user = userEvent.setup();
    const stopFixup = emulateChromiumFocusFixup();
    let notifications: HeldNotifications | undefined;
    try {
      const control = await screen.findByRole("button", { name });
      act(() => control.focus());
      await user.keyboard("{Enter}");
      await waitFor(() => expect(patches).toHaveBeenCalledTimes(1));
      await afterFrameAndTasks();
      await act(async () =>
        saved.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
      );
      await afterFrameAndTasks();
      expect(header.getIssue).toHaveBeenCalled();
      expect(document.activeElement).toBe(control);
      notifications = holdNotifications();
      await act(async () => read.resolve(landed));
      notifications.tell();
      await afterFrameAndTasks();
      expect(control).not.toBeInTheDocument();
      expect(focusName()).toBe(next);
    } finally {
      notifications?.tell();
      await act(async () => {
        saved.resolve(landed);
        read.resolve(landed);
      });
      stopFixup();
      header.unmount();
      patches.mockRestore();
    }
  }
);

const conflict = fixtureRefusal("conflict");

const parent: IssueDetails = {
  ...issue,
  children:
    conflict.issues?.map((child) => ({
      ...child,
      active_at: issue.updated_at,
      blockers: [],
      external_links: [],
      relation: undefined,
      subtree_done: child.status === "done" ? 1 : 0,
      subtree_total: 1,
    })) ?? [],
};

const closedParent: IssueDetails = {
  ...parent,
  closed_at: issue.updated_at,
  last_seq: 2,
  status: "done",
};

function answerTheQuestion(saved: Promise<StatusChangeAnswer>) {
  return answerStatusChanges().mockImplementation(async (_key, input) => {
    if (!input.dry_run) return saved;
    if (!input.include_children && !input.unlink_children) throw conflict;
    return fixtureAnswer("dry-run");
  });
}

async function moveThemWithIt(user: UserEvent): Promise<HTMLElement> {
  const opener = await screen.findByRole("button", { name: CONTROL_LABELS.close_issue });
  act(() => opener.focus());
  await user.keyboard("{Enter}");
  const dialog = within(await screen.findByRole("dialog", { name: "Move CORE-1 to Done?" }));
  const choice = dialog.getByRole("button", { name: "Move them with it" });
  await waitFor(() => expect(choice).not.toHaveAttribute("aria-disabled"));
  act(() => choice.focus());
  await user.keyboard("{Enter}");
  await waitFor(() => expect(choice).toHaveTextContent("Saving…"));
  await afterFrameAndTasks();
  return opener;
}

test("a choice of the parent-status question hands the focus on once its write lands", async () => {
  const saved = Promise.withResolvers<StatusChangeAnswer>();
  const requests = answerTheQuestion(saved.promise);
  const header = renderIssueHeader(parent);
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  let notifications: HeldNotifications | undefined;
  const answer = { ...fixtureAnswer("dry-run"), issue: closedParent };
  try {
    const opener = await moveThemWithIt(user);
    header.getIssue.mockResolvedValue(closedParent);
    notifications = holdNotifications();
    await act(async () => saved.resolve(answer));
    notifications.tell();
    await afterFrameAndTasks();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(focusName()).toBe(CONTROL_LABELS.reopen_into_backlog);
  } finally {
    notifications?.tell();
    await act(async () => saved.resolve(answer));
    stopFixup();
    header.unmount();
    requests.mockRestore();
  }
});

test("a choice of the parent-status question that lands as already made hands the focus on once the read after it draws the issue done", async () => {
  const saved = Promise.withResolvers<StatusChangeAnswer>();
  const reread = Promise.withResolvers<IssueDetails>();
  const requests = answerTheQuestion(saved.promise);
  const header = renderIssueHeader(parent);
  const user = userEvent.setup();
  const stopFixup = emulateChromiumFocusFixup();
  try {
    const opener = await moveThemWithIt(user);
    header.getIssue.mockReturnValue(reread.promise);
    await act(async () =>
      saved.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }))
    );
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    await act(async () => reread.resolve(closedParent));
    await afterFrameAndTasks();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(opener).not.toBeInTheDocument();
    expect(focusName()).toBe(CONTROL_LABELS.reopen_into_backlog);
  } finally {
    await act(async () => {
      saved.resolve(fixtureAnswer("dry-run"));
      reread.resolve(closedParent);
    });
    stopFixup();
    header.unmount();
    requests.mockRestore();
  }
});

test("the title's paint is the header's time on the issue page's first load", async () => {
  const header = renderIssueHeader(issue, {
    children: (
      <div role="tabpanel">
        <p {...{ elementtiming: "issue-page-content" }}>{PAGE_TEXT}</p>
      </div>
    ),
  });
  const timing = elementTimingObserver();
  const marks = spyOn(rum, "rumMark").mockImplementation(() => {});
  try {
    const title = await screen.findByRole("heading", { level: 1, name: issue.title });
    timing.install();
    const stop = startFirstLoad(
      { issueKey: issue.key, kind: "issue", tab: "spec" },
      { kind: "navigation" }
    );
    timing.emit([elementPaint(screen.getByText(PAGE_TEXT), 30), elementPaint(title, 40)]);
    stop();
    await waitFor(() =>
      expect(marks).toHaveBeenCalledWith(TIMING_MARK.firstLoad, expect.anything())
    );
    expect(marks.mock.calls.find(([name]) => name === TIMING_MARK.firstLoad)?.[1]).toMatchObject({
      ended: "left",
      first_screen_missing: false,
      first_screen_ms: 40,
    });
  } finally {
    resetFirstLoads();
    marks.mockRestore();
    timing.restore();
    header.unmount();
  }
});
