import { afterEach, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { onlineManager, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { onRealTurns, realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { PICK_WAYS, pickBy, pickIn } from "../../__tests__/issue-picks";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { userOnFakeClock } from "../../__tests__/user";
import { type ApiError, api, notOfferedYetError } from "../../api/client";
import { APP_QUERY_DEFAULTS, DispatchQueryClient } from "../../api/query-client";
import type { Member } from "../../api/types";
import { ACTION_BOUND_MS } from "../../components/focus-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MembersSection } from "./MembersSection";

const EMAIL = "guest@example.com";
const member: Member = { email: EMAIL, member_kind: "full" };
const PAGE = { items: [member], limit: 100, offset: 0, total: 1 };

let client: DispatchQueryClient;
let listMembers: Mock<typeof api.listMembers>;
let putMember: Mock<typeof api.putMember>;
const restores: (() => void)[] = [];

beforeEach(() => {
  client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  listMembers = spyOn(api, "listMembers").mockResolvedValue(PAGE);
  putMember = spyOn(api, "putMember");
  restores.push(
    emulateChromiumFocusFixup(),
    () => listMembers.mockRestore(),
    () => putMember.mockRestore()
  );
});

afterEach(() => {
  cleanup();
  client.clear();
  for (const restore of restores.splice(0)) restore();
});

function renderMembers(): void {
  render(
    <QueryClientProvider client={client}>
      <main>
        <button type="button">Settings sections</button>
        <MembersSection />
      </main>
    </QueryClientProvider>
  );
}

const memberKind = () => screen.findByRole("combobox", { name: `Member kind for ${EMAIL}` });

const readAgain = () => act(() => client.invalidateQueries({ queryKey: ["members"] }));

test("a member's kind keeps its select and the focus when the read after it meets a server that does not offer members yet", async () => {
  putMember.mockImplementation(async () => {
    await frameAndTasks();
    listMembers.mockRejectedValue(notOfferedYetError());
    return { ...member, member_kind: "restricted" };
  });
  renderMembers();
  const kind = await memberKind();
  await pickIn(userEvent.setup(), () => kind, "Limited member");
  await waitFor(() => expect(putMember).toHaveBeenCalledTimes(1));
  await screen.findByRole("button", { name: "Retry" });
  expect(kind).toBeInTheDocument();
  expect(kind).toHaveFocus();
});

test("a member's kind can still be changed after a later read of the members gets no answer", async () => {
  putMember.mockResolvedValue({ ...member, member_kind: "restricted" });
  renderMembers();
  const kind = await memberKind();
  act(() => kind.focus());
  listMembers.mockRejectedValue(noAnswer());
  await readAgain();
  expectKept("the members", kind, "the member's kind");
  expect(kind).not.toHaveAttribute("aria-disabled");

  await pickIn(userEvent.setup(), () => kind, "Limited member");
  await waitFor(() => expect(putMember).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(kind).toHaveTextContent(/^Limited member$/));
});

test("the members go when Dispatch refuses a later read of them, and stay gone while the next gets no answer", async () => {
  renderMembers();
  await memberKind();
  listMembers.mockRejectedValue(refusal());
  await readAgain();
  expect(screen.queryByText(EMAIL)).not.toBeInTheDocument();
  screen.getByText("You cannot read this");

  listMembers.mockRejectedValue(noAnswer());
  await readAgain();
  expect(screen.queryByText(EMAIL)).not.toBeInTheDocument();
  screen.getByText("You cannot read this");
});

async function returnAfterNextPage(error: ApiError): Promise<void> {
  client.setDefaultOptions({ queries: { ...APP_QUERY_DEFAULTS, retry: false } });
  listMembers.mockResolvedValue({ ...PAGE, total: 250 });
  renderMembers();
  await memberKind();
  listMembers.mockRejectedValue(error);
  await userEvent.setup().click(screen.getByRole("button", { name: "Next members" }));
  await screen.findByText(error.message);
  cleanup();
  listMembers.mockClear();
  renderMembers();
  await screen.findByRole("heading", { name: "Members" });
}

test("the first page of the members stays away from a reader who comes back after Dispatch refused the next page, until a read of it succeeds", async () => {
  await returnAfterNextPage(refusal());
  expect(screen.queryByText(EMAIL)).not.toBeInTheDocument();
  expect(screen.queryByRole("combobox")).not.toBeInTheDocument();
  screen.getByText("You cannot read this");

  listMembers.mockRejectedValue(noAnswer());
  await readAgain();
  expect(screen.queryByText(EMAIL)).not.toBeInTheDocument();
  screen.getByText("You cannot read this");

  listMembers.mockResolvedValue(PAGE);
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  await memberKind();
  expect(screen.queryByText("You cannot read this")).not.toBeInTheDocument();
});

test("the first page of the members is there for a reader who comes back after the next page got no answer", async () => {
  await returnAfterNextPage(noAnswer());
  expect(await memberKind()).not.toHaveAttribute("aria-disabled");
  expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  expect(listMembers).not.toHaveBeenCalled();
});

test("the members go when Dispatch refuses a read of them after a release's older server said that it has no such list, and a later such answer does not bring them back", async () => {
  renderMembers();
  await memberKind();
  listMembers.mockRejectedValue(notOfferedYetError());
  await readAgain();
  screen.getByText(EMAIL);

  for (const answer of [refusal(), notOfferedYetError()]) {
    listMembers.mockRejectedValue(answer);
    await readAgain();
    expect(screen.queryByText(EMAIL)).not.toBeInTheDocument();
    screen.getByText("You cannot read this");
  }
});

test("the members go when a release's older server and then a refusal answer two attempts of one read, and return only after an answer", async () => {
  client.clear();
  client = new DispatchQueryClient({ defaultOptions: { queries: { retryDelay: 0 } } });
  renderMembers();
  await memberKind();
  listMembers.mockClear();
  listMembers.mockRejectedValueOnce(notOfferedYetError()).mockRejectedValue(refusal());
  await readAgain();
  expect(listMembers).toHaveBeenCalledTimes(2);
  expect(screen.queryByText(EMAIL) === null, "the same-read refusal removes the member").toBe(true);
  expect(screen.queryByText("You cannot read this") !== null, "the refusal is shown").toBe(true);

  listMembers.mockRejectedValue(noAnswer());
  await readAgain();
  expect(screen.queryByText(EMAIL) === null, "no answer keeps the refused member hidden").toBe(
    true
  );
  expect(screen.queryByText("You cannot read this") !== null, "the refusal still stands").toBe(
    true
  );

  listMembers.mockResolvedValue(PAGE);
  await readAgain();
  await memberKind();
  expect(screen.queryByText("You cannot read this") === null, "an answer clears the refusal").toBe(
    true
  );
});

const turnPage = async (name: string) => {
  const page = Promise.withResolvers<typeof PAGE>();
  listMembers.mockClear();
  listMembers.mockReturnValue(page.promise);
  const button = screen.getByRole("button", { name });
  await pressHeld(userEvent.setup(), button, {
    name,
    sent: () => listMembers.mock.calls.length,
  });
  expect(button).toHaveTextContent("Loading members…");
  expect(screen.getAllByRole("button", { name: "Loading members…" })).toEqual([button]);
  return { button, page };
};

test("Next members and Previous members say that they load, send one read for two presses, and keep the focus once the page is there", async () => {
  listMembers.mockResolvedValue({ ...PAGE, total: 250 });
  renderMembers();
  await memberKind();
  const next = await turnPage("Next members");
  await act(async () => next.page.resolve({ ...PAGE, offset: 100, total: 250 }));
  await screen.findByText("Page 2");
  await afterFrameAndTasks();
  expect(next.button).toHaveTextContent("Next members");
  expect(next.button).not.toHaveAttribute("aria-disabled");
  expect(next.button).toHaveFocus();

  await act(async () => next.button.click());
  await screen.findByText("Page 3");
  client.removeQueries({ queryKey: ["members", 100, 100] });
  const previous = await turnPage("Previous members");
  await act(async () => previous.page.resolve({ ...PAGE, offset: 100, total: 250 }));
  await waitFor(() => expect(previous.button).toHaveTextContent("Previous members"));
  expect(previous.button).toHaveFocus();
});

test("Next members keeps the focus through a read that is out for more than a minute, and hands it to the error's Retry when that read fails", async () => {
  listMembers.mockResolvedValue({ ...PAGE, total: 250 });
  renderMembers();
  await memberKind();
  const page = Promise.withResolvers<typeof PAGE>();
  listMembers.mockReturnValue(page.promise);
  const button = screen.getByRole("button", { name: "Next members" });
  act(() => button.focus());
  jest.useFakeTimers();
  try {
    await userOnFakeClock().keyboard("{Enter}");
    await tick(90_000, 5_000);
  } finally {
    jest.useRealTimers();
  }
  expect(button).toHaveFocus();
  await act(async () => page.reject(noAnswer()));
  await screen.findByRole("button", { name: "Retry" });
  await afterFrameAndTasks();
  expectReplaced("Dispatch is starting", { again: true });
  expect(button).not.toBeInTheDocument();
});

async function cachedPage(name: string, age: "fresh" | "stale" = "fresh"): Promise<HTMLElement> {
  listMembers.mockImplementation(async ({ offset = 0 } = {}) => ({
    ...PAGE,
    offset,
    total: 250,
  }));
  renderMembers();
  await memberKind();
  const away = name === "Previous members" ? "Next members" : "Previous members";
  for (const [control, page] of [
    ["Next members", "Page 2"],
    [away, name === "Previous members" ? "Page 3" : "Page 1"],
  ] as const) {
    await userEvent.setup().click(screen.getByRole("button", { name: control }));
    await screen.findByText(page);
    await waitFor(() => expect(client.isFetching({ queryKey: ["members"] })).toBe(0));
    await afterFrameAndTasks();
  }
  const cached = client.getQueryCache().find({ exact: true, queryKey: ["members", 100, 100] });
  if (cached === undefined) throw new Error("the visited members page was not cached");
  if (age === "stale") act(() => cached.setState({ dataUpdatedAt: 1 }));
  return screen.getByRole("button", { name });
}

test.each([
  ["Previous members", "fresh"],
  ["Previous members", "stale"],
  ["Next members", "fresh"],
  ["Next members", "stale"],
] as const)(
  "%s holds its read of a %s cached page while paused and fetching past the press bound, and hands focus to refusal Retry",
  async (name, age) => {
    const button = await cachedPage(name, age);
    const read = Promise.withResolvers<typeof PAGE>();
    listMembers.mockClear();
    listMembers.mockReturnValue(read.promise);
    act(() => button.focus());
    jest.useFakeTimers();
    try {
      act(() => onlineManager.setOnline(false));
      const user = userOnFakeClock();
      await user.keyboard("{Enter}");
      await onRealTurns(
        () => client.getQueryState(["members", 100, 100])?.fetchStatus === "paused",
        "the cached members page's read to pause"
      );
      await tick(ACTION_BOUND_MS + 1, 5_000);
      expect(button.textContent, "the paused step says that it loads").toContain(
        "Loading members…"
      );
      expect(button.getAttribute("aria-busy"), "the paused step stays busy").toBe("true");
      expect(button.getAttribute("aria-disabled"), "the paused step stays held").toBe("true");
      expect(button.getAttribute("disabled"), "the paused step is not disabled").toBeNull();
      expect(document.activeElement === button, "the paused step retains focus").toBe(true);
      await user.keyboard("{Enter}");
      await user.click(button);
      expect(screen.queryByText("Page 2") !== null, "repeated presses keep page 2").toBe(true);
      expect(listMembers).not.toHaveBeenCalled();
      const other = screen.getByRole("button", {
        name: name === "Previous members" ? "Next members" : "Previous members",
      });
      expect(other.getAttribute("aria-disabled"), "the other pager control stays held").toBe(
        "true"
      );
      await act(async () => other.click());
      expect(screen.queryByText("Page 2") !== null, "the other control cannot change pages").toBe(
        true
      );

      await act(async () => onlineManager.setOnline(true));
      await onRealTurns(
        () => listMembers.mock.calls.length === 1,
        "the cached members page's read to resume"
      );
      await tick(ACTION_BOUND_MS + 1, 5_000);
      expect(button.textContent, "the fetching step says that it loads").toContain(
        "Loading members…"
      );
      expect(button.getAttribute("aria-busy"), "the fetching step stays busy").toBe("true");
      expect(button.getAttribute("aria-disabled"), "the fetching step stays held").toBe("true");
      expect(document.activeElement === button, "the fetching step retains focus").toBe(true);
      await user.keyboard("{Enter}");
      await user.click(button);
      expect(listMembers).toHaveBeenCalledTimes(1);
      expect(listMembers).toHaveBeenCalledWith({ limit: 100, offset: 100 });
      expect(screen.queryByText(EMAIL) !== null, "the cached member stays during the read").toBe(
        true
      );
      expect(screen.queryByText("Page 2") !== null, "repeated fetching presses keep page 2").toBe(
        true
      );
    } finally {
      act(() => onlineManager.setOnline(true));
      realClock();
    }
    await act(async () => read.reject(refusal()));
    const retry = await screen.findByRole("button", { name: "Retry" });
    await afterFrameAndTasks();
    expect(
      screen.queryByText("You cannot read this")?.closest('[role="alert"]')?.contains(retry) ===
        true,
      "the refusal alert contains its Retry"
    ).toBe(true);
    expect(document.activeElement === retry, "the refused step hands focus to Retry").toBe(true);
    expect(button.isConnected, "the refusal removes the pager control").toBe(false);
    expect(screen.queryByText(EMAIL) === null, "the refusal removes the cached member").toBe(true);
  }
);

test("a cached members page stays through no answer to its step and recovers without holding the pager for the refresh", async () => {
  const button = await cachedPage("Previous members");
  client.setDefaultOptions({ queries: { retry: false, retryDelay: 0 } });
  const read = Promise.withResolvers<typeof PAGE>();
  listMembers.mockReturnValue(read.promise);
  await userEvent.setup().click(button);
  expect(button.getAttribute("aria-busy"), "the cached page step starts busy").toBe("true");
  jest.useFakeTimers();
  try {
    await act(async () => read.reject(noAnswer()));
    await tick(1_000, 500);
  } finally {
    realClock();
  }
  await waitFor(() =>
    expect(button.textContent, "the no-answer step returns to its idle words").toContain(
      "Previous members"
    )
  );
  expect(
    screen.queryByText("Could not refresh the members. Showing what was last loaded.") !== null,
    "the no-answer step keeps the refresh warning"
  ).toBe(true);
  expect(document.activeElement === button, "the no-answer step retains focus").toBe(true);
  expect(button.getAttribute("aria-busy"), "the no-answer step is no longer busy").toBeNull();
  expect(button.getAttribute("aria-disabled"), "the no-answer step releases the pager").toBeNull();
  expect(screen.queryByText("Page 2") !== null, "the no-answer step keeps page 2").toBe(true);

  const recovery = Promise.withResolvers<typeof PAGE>();
  listMembers.mockReturnValue(recovery.promise);
  act(() => void client.invalidateQueries({ queryKey: ["members"] }));
  expect(button.textContent, "recovery keeps the pager's idle words").toContain("Previous members");
  expect(button.getAttribute("aria-busy"), "recovery does not make the pager busy").toBeNull();
  expect(button.getAttribute("aria-disabled"), "recovery does not hold the pager").toBeNull();
  await act(async () => recovery.resolve({ ...PAGE, offset: 100, total: 250 }));
  await waitFor(() =>
    expect(
      screen.queryByText("Could not refresh the members. Showing what was last loaded.") === null,
      "the recovery answer clears the refresh warning"
    ).toBe(true)
  );
  expect(document.activeElement === button, "the recovery answer leaves focus on the pager").toBe(
    true
  );
});

test("a background refresh after a cached page step answers neither holds its pager nor grants a new press when it is refused", async () => {
  const button = await cachedPage("Previous members");
  const read = Promise.withResolvers<typeof PAGE>();
  listMembers.mockReturnValue(read.promise);
  const background = Promise.withResolvers<typeof PAGE>();
  jest.useFakeTimers();
  try {
    await userOnFakeClock().click(button);
    await act(async () => read.resolve({ ...PAGE, offset: 100, total: 250 }));
    await onRealTurns(
      () =>
        client.getQueryState(["members", 100, 100])?.fetchStatus === "idle" &&
        button.textContent === "Previous members",
      "the cached members page step to answer"
    );
    listMembers.mockReturnValue(background.promise);
    await tick(ACTION_BOUND_MS + 1, 5_000);
    act(() => void client.invalidateQueries({ queryKey: ["members"] }));
    expect(button.textContent, "a later refresh keeps the pager's idle words").toContain(
      "Previous members"
    );
    expect(
      button.getAttribute("aria-busy"),
      "a later refresh does not make the pager busy"
    ).toBeNull();
    expect(
      button.getAttribute("aria-disabled"),
      "a later refresh does not hold the pager"
    ).toBeNull();
    expect(document.activeElement === button, "a later refresh leaves focus on the pager").toBe(
      true
    );
    await tick(ACTION_BOUND_MS + 1, 5_000);
  } finally {
    realClock();
  }
  await act(async () => background.reject(refusal()));
  const retry = await screen.findByRole("button", { name: "Retry" });
  await afterFrameAndTasks();
  expect(document.activeElement === retry, "the background refusal acquires no Retry focus").toBe(
    false
  );
  expect(button.isConnected, "the background refusal removes the pager").toBe(false);
  expect(document.activeElement === document.body, "the ended press grants no focus handoff").toBe(
    true
  );
});

test("a fresh cached members step that starts no read stays idle and gains no press from a later refresh", async () => {
  client.setDefaultOptions({ queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } });
  const button = await cachedPage("Previous members");
  const background = Promise.withResolvers<typeof PAGE>();
  listMembers.mockClear();
  jest.useFakeTimers();
  try {
    await userOnFakeClock().click(button);
    await tick(200, 50);
    expect(screen.queryByText("Page 2") !== null, "fresh cached navigation reaches page 2").toBe(
      true
    );
    expect(listMembers).not.toHaveBeenCalled();
    expect(button.textContent, "fresh cached navigation keeps idle words").toContain(
      "Previous members"
    );
    expect(button.getAttribute("aria-busy"), "fresh cached navigation stays idle").toBeNull();
    expect(
      button.getAttribute("aria-disabled"),
      "fresh cached navigation leaves the pager free"
    ).toBeNull();
    expect(document.activeElement === button, "fresh cached navigation retains focus").toBe(true);
    listMembers.mockReturnValue(background.promise);
    await tick(ACTION_BOUND_MS + 1, 5_000);
    act(() => void client.invalidateQueries({ queryKey: ["members"] }));
    expect(listMembers).toHaveBeenCalledTimes(1);
    expect(button.textContent, "the fresh page's later refresh keeps idle words").toContain(
      "Previous members"
    );
    expect(
      button.getAttribute("aria-busy"),
      "the fresh page's later refresh stays idle"
    ).toBeNull();
    expect(
      button.getAttribute("aria-disabled"),
      "the fresh page's later refresh leaves the pager free"
    ).toBeNull();
    await tick(ACTION_BOUND_MS + 1, 5_000);
  } finally {
    realClock();
  }
  await act(async () => background.reject(refusal()));
  const retry = await screen.findByRole("button", { name: "Retry" });
  await afterFrameAndTasks();
  expect(document.activeElement === retry, "the fresh step grants no later Retry focus").toBe(
    false
  );
  expect(document.activeElement === document.body, "the fresh step's press is not revived").toBe(
    true
  );
});

test("a no-answer ending of a cached members step keeps its press for a refusal in the following refresh", async () => {
  const button = await cachedPage("Previous members");
  client.setDefaultOptions({ queries: { retry: false, retryDelay: 0 } });
  const read = Promise.withResolvers<typeof PAGE>();
  listMembers.mockReturnValue(read.promise);
  await userEvent.setup().click(button);
  jest.useFakeTimers();
  try {
    await act(async () => read.reject(noAnswer()));
    await tick(1_000, 500);
    expect(
      screen.queryByText("Could not refresh the members. Showing what was last loaded.") !== null,
      "the unanswered cached step keeps the refresh warning"
    ).toBe(true);
    expect(document.activeElement === button, "the unanswered cached step retains focus").toBe(
      true
    );
    expect(
      button.getAttribute("aria-busy"),
      "the unanswered cached step releases its busy state"
    ).toBeNull();
    const refresh = Promise.withResolvers<typeof PAGE>();
    listMembers.mockReturnValue(refresh.promise);
    act(() => void client.invalidateQueries({ queryKey: ["members"] }));
    await act(async () => refresh.reject(refusal()));
    await tick(300, 100);
    const retry = screen.queryByRole("button", { name: "Retry" });
    expect(
      retry !== null &&
        screen.queryByText("You cannot read this")?.closest('[role="alert"]')?.contains(retry) ===
          true,
      "the refusal alert contains its Retry during the unanswered grace"
    ).toBe(true);
    expect(
      document.activeElement === retry,
      "the unanswered grace hands focus to refusal Retry"
    ).toBe(true);
  } finally {
    realClock();
  }
});

test.each(["leaves", "leaves and comes back"])(
  "a cached members step hands no focus to refusal Retry when the reader %s while its read is out",
  async (departure) => {
    const button = await cachedPage("Previous members");
    const read = Promise.withResolvers<typeof PAGE>();
    listMembers.mockReturnValue(read.promise);
    await userEvent.setup().click(button);
    const elsewhere = screen.getByRole("button", { name: "Settings sections" });
    act(() => elsewhere.focus());
    if (departure === "leaves and comes back") act(() => button.focus());
    jest.useFakeTimers();
    try {
      await tick(ACTION_BOUND_MS + 1, 5_000);
    } finally {
      realClock();
    }
    await act(async () => read.reject(refusal()));
    const retry = await screen.findByRole("button", { name: "Retry" });
    await afterFrameAndTasks();
    expect(document.activeElement === retry, "a departed press grants no refusal Retry focus").toBe(
      false
    );
    if (departure === "leaves") {
      expect(
        document.activeElement === elsewhere,
        "the surviving control keeps the reader's focus"
      ).toBe(true);
    } else {
      expect(
        document.activeElement === document.body,
        "returning focus grants no new handoff"
      ).toBe(true);
    }
  }
);

test.each(PICK_WAYS)(
  "a member's kind keeps the focus, takes no second pick and says that it saves until its write ends, picked %s",
  async (how) => {
    const saved = Promise.withResolvers<Member>();
    putMember.mockReturnValue(saved.promise);
    renderMembers();
    const kind = await memberKind();
    const user = userEvent.setup();
    await pickBy(how, user, kind, "Limited member");
    await waitFor(() => expect(putMember).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(kind).toHaveFocus();
    expect(kind).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("status")).toHaveTextContent("Saving…");
    await user.keyboard("l");
    await pickBy("with the arrows and Enter", user, kind, "Limited member");
    await user.keyboard("{Escape}");
    await waitFor(() => expect(kind).toHaveAttribute("aria-expanded", "false"));
    expect(putMember).toHaveBeenCalledTimes(1);

    await act(async () => saved.resolve({ ...member, member_kind: "restricted" }));
    await waitFor(() => expect(kind).not.toHaveAttribute("aria-disabled"));
    expect(screen.queryByRole("status")).toBeNull();
    expect(kind).toHaveFocus();
  }
);

test.each(PICK_WAYS)(
  "a member's kind hands the focus to the error's Retry when Dispatch refuses the read after it, picked %s",
  async (how) => {
    putMember.mockImplementation(async () => {
      await frameAndTasks();
      listMembers.mockRejectedValue(refusal());
      return { ...member, member_kind: "restricted" };
    });
    renderMembers();
    const kind = await memberKind();
    await pickBy(how, userEvent.setup(), kind, "Limited member");
    await waitFor(() => expect(kind).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expectReplaced("You cannot read this");
  }
);

test("Retry of members that never loaded stays while its read is out, sends one read for two presses, and hands the focus on once they load", async () => {
  listMembers.mockRejectedValue(noAnswer());
  renderMembers();
  const retry = await screen.findByRole("button", { name: "Retry" });
  const read = Promise.withResolvers<typeof PAGE>();
  listMembers.mockClear();
  listMembers.mockReturnValue(read.promise);
  await pressHeld(userEvent.setup(), retry, {
    name: "Retry",
    sent: () => listMembers.mock.calls.length,
  });
  expect(retry).toHaveTextContent("Retrying…");
  await act(async () => read.resolve(PAGE));
  await memberKind();
  await afterFrameAndTasks();
  expect(screen.getByRole("button", { name: "Settings sections" })).toHaveFocus();
});
