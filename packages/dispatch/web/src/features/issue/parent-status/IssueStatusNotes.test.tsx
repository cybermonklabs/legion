import { expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { settle } from "../../../__tests__/fake-clock";
import type { StatusChangeAnswer, StatusChangeInput } from "../../../api/types";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { SendStoppedError } from "../../writes/keyed-write";
import { IssueStatusNotes } from "./IssueStatusNotes";
import { answerStatusChanges, fixtureAnswer, fixtureRefusal } from "./status-change-fixtures";
import {
  type ParentStatusMove,
  type StatusMove,
  type StatusMoveEnd,
  stoppedStatusChangeNote,
  useParentStatusMove,
} from "./useParentStatusMove";

function requestOf(input: StatusChangeInput): string {
  const option = input.include_children
    ? "include_children"
    : input.unlink_children
      ? "unlink_children"
      : input.include_parent
        ? "include_parent"
        : "no option";
  return `${input.dry_run === true ? "dry run" : "write"} of ${input.status} with ${option}`;
}

function answerBy(table: Readonly<Record<string, () => Promise<StatusChangeAnswer>>>) {
  const statusChanges = answerStatusChanges();
  statusChanges.mockImplementation(async (_key, input) => {
    const answer = table[requestOf(input)];
    if (answer === undefined) throw new Error(`no answer for the ${requestOf(input)}`);
    return answer();
  });
  return statusChanges;
}

const never = () => new Promise<StatusChangeAnswer>(() => {});
const refuse = (refusal: Error) => () => Promise.reject(refusal);

function renderHeaderNotes() {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let current: ParentStatusMove | undefined;
  function Surface(): ReactNode {
    const parentStatus = useParentStatusMove();
    current = parentStatus;
    return (
      <IssueStatusNotes
        issueKey="ACME-4"
        noteClassName="text-sm"
        statusMove={{ question: parentStatus.question, refusal: parentStatus.refusal }}
      />
    );
  }
  const view = render(
    <MemoryRouter initialEntries={["/issues/ACME-4"]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <Surface />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const hook = (): ParentStatusMove => {
    if (current === undefined) throw new Error("the surface has not rendered");
    return current;
  };
  const start = async (move: StatusMove): Promise<{ ended: Promise<StatusMoveEnd> }> => {
    let ended: Promise<StatusMoveEnd> = Promise.resolve({ kind: "busy" });
    await act(async () => {
      ended = hook().move(move);
      await settle();
    });
    return { ended };
  };
  return { client, hook, start, unmount: view.unmount };
}

function closeAcme4(patch = mock(() => {})): StatusMove & { patch: typeof patch } {
  return { key: "ACME-4", patch, related: true, status: "done" };
}

const question = () => screen.getByRole("dialog", { name: "Move ACME-4 to Done?" });
const choice = (name: string) => within(question()).getByRole("button", { name });

const closeWays: readonly [string, (user: UserEvent) => Promise<void>][] = [
  ["Keep as it is", (user) => user.click(choice("Keep as it is"))],
  ["Cancel", (user) => user.click(choice("Cancel"))],
  ["Escape", (user) => user.keyboard("{Escape}")],
  [
    "backdrop",
    (user) => {
      const backdrop = document.querySelector('[aria-hidden="true"]');
      if (!(backdrop instanceof HTMLElement)) throw new Error("expected backdrop");
      return user.click(backdrop);
    },
  ],
];

for (const [name, close] of closeWays) {
  test(`writing: ${name} closes the question with kind "writing" while the chosen write is out`, async () => {
    answerBy({
      "dry run of done with no option": refuse(fixtureRefusal("conflict")),
      "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
      "dry run of done with unlink_children": never,
      "write of done with include_children": never,
    });
    const user = userEvent.setup();
    const surface = renderHeaderNotes();
    try {
      const { ended } = await surface.start(closeAcme4());
      await user.click(choice("Move them with it"));
      await waitFor(() => expect(choice("Saving…")).toBeDisabled());
      await close(user);
      expect(await ended).toEqual({ kind: "writing" });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    } finally {
      surface.unmount();
    }
  });
}

test("writing: a chosen write stopped after the question closed shows the stopped note, never Couldn't change the status, and reads the issues again", async () => {
  const write = Promise.withResolvers<StatusChangeAnswer>();
  answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": () => write.promise,
    "dry run of backlog with no option": async () => fixtureAnswer("dry-run"),
  });
  const user = userEvent.setup();
  const surface = renderHeaderNotes();
  const invalidated = spyOn(surface.client, "invalidateQueries");
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    await user.keyboard("{Escape}");
    expect(await ended).toEqual({ kind: "writing" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();

    await act(async () => {
      write.reject(new SendStoppedError());
      await settle();
    });
    const alert = await screen.findByRole("alert");
    expect(alert.closest('[role="dialog"]')).toBeNull();
    expect(alert).toHaveTextContent(stoppedStatusChangeNote());
    expect(alert.textContent).not.toContain("Couldn't change the status");
    expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
      ["issue"],
      ["issues"],
    ]);

    // The next move clears the stopped note.
    await surface.start({ key: "ACME-4", patch: mock(() => {}), related: true, status: "backlog" });
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    invalidated.mockRestore();
    surface.unmount();
  }
});

test("writing: a PARENT_STATUS_CONFLICT of a later step after the question closed shows the refusal outside any dialog without reopening or re-checking", async () => {
  const conflict = fixtureRefusal("conflict-midway");
  const write = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": () => write.promise,
  });
  const user = userEvent.setup();
  const surface = renderHeaderNotes();
  const invalidated = spyOn(surface.client, "invalidateQueries");
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    await user.click(choice("Keep as it is"));
    expect(await ended).toEqual({ kind: "writing" });

    await act(async () => {
      write.reject(conflict);
      await settle();
    });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent(conflict.message);
    // Already-committed steps are read again, and no second round of dry runs goes out.
    expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
      ["issue", "ACME-8"],
      ["issues"],
    ]);
    expect(statusChanges).toHaveBeenCalledTimes(4);
  } finally {
    invalidated.mockRestore();
    surface.unmount();
  }
});

test("writing: a landing after the question closed still lands without disturbing a newer question", async () => {
  const answer = fixtureAnswer("changed");
  const firstWrite = Promise.withResolvers<StatusChangeAnswer>();
  answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": () => firstWrite.promise,
    "dry run of backlog with no option": refuse(fixtureRefusal("conflict")),
    "dry run of backlog with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of backlog with unlink_children": never,
  });
  const user = userEvent.setup();
  const surface = renderHeaderNotes();
  const invalidated = spyOn(surface.client, "invalidateQueries");
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    await user.keyboard("{Escape}");
    expect(await ended).toEqual({ kind: "writing" });

    // A second question opens while the first chosen write is still out.
    await surface.start({ key: "ACME-4", patch: mock(() => {}), related: true, status: "backlog" });
    const secondDialog = screen.getByRole("dialog", { name: "Move ACME-4 to Backlog?" });

    // The first write lands: its changed issues are read again, and the second question stays open.
    await act(async () => {
      firstWrite.resolve(answer);
      await settle();
    });
    expect(screen.getByRole("dialog", { name: "Move ACME-4 to Backlog?" })).toBe(secondDialog);
    expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
      ["issue", "ACME-1"],
      ["issue", "ACME-3"],
      ["issue", "ACME-2"],
      ["issues"],
    ]);
  } finally {
    invalidated.mockRestore();
    surface.unmount();
  }
});

test("writing: unmounting while a chosen write is out ends the move as writing and a later landing still lands", async () => {
  const answer = fixtureAnswer("changed");
  const write = Promise.withResolvers<StatusChangeAnswer>();
  answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": () => write.promise,
  });
  const user = userEvent.setup();
  const surface = renderHeaderNotes();
  const invalidated = spyOn(surface.client, "invalidateQueries");
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    surface.unmount();
    expect(await ended).toEqual({ kind: "writing" });

    await act(async () => {
      write.resolve(answer);
      await settle();
    });
    expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
      ["issue", "ACME-1"],
      ["issue", "ACME-3"],
      ["issue", "ACME-2"],
      ["issues"],
    ]);
  } finally {
    invalidated.mockRestore();
    surface.unmount();
  }
});
