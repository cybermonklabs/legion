import { afterEach, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { userOnFakeClock } from "../../__tests__/user";
import { api, notOfferedYetError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Member } from "../../api/types";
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
  const getMe = spyOn(api, "getMe").mockResolvedValue({
    admin: true,
    cut: null,
    kind: "user",
    member_kind: "full",
    person: "alice",
    project: null,
    project_scope: null,
    scopes: [],
    service: null,
    session: null,
    sign_in_required: false,
  });
  listMembers = spyOn(api, "listMembers").mockResolvedValue(PAGE);
  putMember = spyOn(api, "putMember");
  restores.push(
    emulateChromiumFocusFixup(),
    () => getMe.mockRestore(),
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

const memberKind = () =>
  screen.findByRole<HTMLSelectElement>("combobox", { name: `Member kind for ${EMAIL}` });

const readAgain = () => act(() => client.invalidateQueries({ queryKey: ["members"] }));

test("a member's kind keeps its select and the focus when the read after it meets a server that does not offer members yet", async () => {
  putMember.mockImplementation(async () => {
    await frameAndTasks();
    listMembers.mockRejectedValue(notOfferedYetError());
    return { ...member, member_kind: "restricted" };
  });
  renderMembers();
  const kind = await memberKind();
  await userEvent.setup().selectOptions(kind, "restricted");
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

  await userEvent.setup().selectOptions(kind, "restricted");
  await waitFor(() => expect(putMember).toHaveBeenCalledTimes(1));
  await waitFor(() => expect(kind.value).toBe("restricted"));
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
  expectReplaced("Dispatch is starting");
  expect(button).not.toBeInTheDocument();
});

test("a member's kind hands the focus to the error's Retry when Dispatch refuses the read after it", async () => {
  putMember.mockImplementation(async () => {
    await frameAndTasks();
    listMembers.mockRejectedValue(refusal());
    return { ...member, member_kind: "restricted" };
  });
  renderMembers();
  const kind = await memberKind();
  await userEvent.setup().selectOptions(kind, "restricted");
  await waitFor(() => expect(kind).not.toBeInTheDocument());
  await afterFrameAndTasks();
  expectReplaced("You cannot read this");
});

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
