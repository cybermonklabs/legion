import { expect, jest, type Mock, mock, spyOn, test } from "bun:test";
import { NO_ROUTE_ROLLING_RELEASE_MESSAGE } from "@legion/contracts";
import { QueryClient, QueryClientProvider, skipToken, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { type ReactNode, useLayoutEffect } from "react";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";
import { realClock, settle, tick } from "../../../__tests__/fake-clock";
import { heldNotDisabled, pressHeld, tabComesBackTo } from "../../../__tests__/held-press";
import { keyedAttempt } from "../../../__tests__/keyed-attempt";
import { lateEndings } from "../../../__tests__/late-endings";
import { answerRequests } from "../../../__tests__/network";
import { ApiError } from "../../../api/client";
import type { IssueDetails, StatusChangeAnswer, StatusChangeInput } from "../../../api/types";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { stoppedWriteNote } from "../../writes/keyed-write";
import { refusedNote } from "../../writes/useKeyedWrite";
import { ParentStatusDialog } from "./ParentStatusDialog";
import {
  answerStatusChanges,
  fixtureAnswer,
  fixtureRefusal,
  type StatusChangeAnswerer,
} from "./status-change-fixtures";
import {
  cardClosesOverOpenChild,
  issueClosesOverOpenChild,
  type ParentStatusMove,
  type StatusMove,
  type StatusMoveEnd,
  useParentStatusMove,
} from "./useParentStatusMove";

function requestOf(input: StatusChangeInput): string {
  const option = input.include_children
    ? "include_children"
    : input.unlink_children
      ? "unlink_children"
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

function requests(statusChanges: Mock<StatusChangeAnswerer>): string[] {
  return statusChanges.mock.calls.map(([, input]) => requestOf(input));
}

const never = () => new Promise<StatusChangeAnswer>(() => {});
const refuse = (refusal: ApiError) => () => Promise.reject(refusal);

function renderSurface() {
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  let current: ParentStatusMove | undefined;
  let navigateTo: NavigateFunction | undefined;
  function Surface(): ReactNode {
    const parentStatus = useParentStatusMove();
    const navigate = useNavigate();
    useLayoutEffect(() => {
      current = parentStatus;
      navigateTo = navigate;
    }, [navigate, parentStatus]);
    return (
      <>
        <output aria-label="Pending status">{parentStatus.pending?.status ?? ""}</output>
        {parentStatus.refusal === undefined ? null : (
          <p role="alert">{refusedNote("change the status of ACME-4", parentStatus.refusal)}</p>
        )}
        {parentStatus.question === undefined ? null : (
          <ParentStatusDialog question={parentStatus.question} />
        )}
      </>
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
  const navigate = (to: string) =>
    act(() => {
      if (navigateTo === undefined) throw new Error("the surface has not rendered");
      void navigateTo(to);
    });
  return { client, hook, navigate, start, unmount: view.unmount };
}

function closeAcme4(patch = mock(() => {})): StatusMove & { patch: typeof patch } {
  return { key: "ACME-4", patch, refusable: true, status: "done" };
}

const pendingStatus = () => screen.getByRole("status", { name: "Pending status" });
const pendingStatusBehind = () =>
  screen.getByRole("status", { hidden: true, name: "Pending status" });
const question = () => screen.getByRole("dialog", { name: "Move ACME-4 to Done?" });
const choice = (name: string) => within(question()).getByRole("button", { name });

test("idle: a status the page knows the rule cannot refuse sends the PATCH as today, and no dry run", async () => {
  const statusChanges = answerStatusChanges();
  const surface = renderSurface();
  try {
    const move = { ...closeAcme4(), refusable: false };
    const { ended } = await surface.start(move);
    expect(await ended).toEqual({ kind: "patched" });
    expect(move.patch).toHaveBeenCalledTimes(1);
    expect(statusChanges).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("idle: a close of an issue with an open child shows it as pending and sends the dry run", async () => {
  const statusChanges = answerBy({ "dry run of done with no option": never });
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    await surface.start(move);
    expect(statusChanges).toHaveBeenCalledWith(
      "ACME-4",
      { dry_run: true, status: "done" },
      expect.objectContaining({ ...keyedAttempt, login: "alice" })
    );
    expect(pendingStatus()).toHaveTextContent("done");
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("checking: the dry run answers 200, and the PATCH goes as today", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": async () => fixtureAnswer("dry-run"),
  });
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    expect(await ended).toEqual({ kind: "patched" });
    expect(move.patch).toHaveBeenCalledTimes(1);
    expect(statusChanges.mock.invocationCallOrder[0]).toBeLessThan(
      move.patch.mock.invocationCallOrder[0] ?? 0
    );
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    expect(pendingStatus()).toHaveTextContent("");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    surface.unmount();
  }
});

test("checking: the dry run answers 409 PARENT_STATUS_CONFLICT, and the dialog lists the issues and sends each choice's dry run", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": never,
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    await surface.start(move);
    const listed = within(question()).getByRole("list", { name: "Issues that stop this change" });
    expect(
      within(listed)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["ACME-5 Child in work (child, Todo)"]);
    expect(question()).toHaveTextContent("A closed issue has no open issue below it.");
    expect(choice("Move them with it")).toHaveAttribute("aria-disabled", "true");
    expect(choice("Unlink them")).toHaveAttribute("aria-disabled", "true");
    expect(requests(statusChanges)).toEqual([
      "dry run of done with no option",
      "dry run of done with include_children",
      "dry run of done with unlink_children",
    ]);
    expect(pendingStatusBehind()).toHaveTextContent("done");
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("checking: a 409 that names an issue below a closed child lists it as below the issue, and offers Move them with it alone", async () => {
  const conflict = fixtureRefusal("conflict");
  const below = new ApiError(409, {
    changed: [],
    code: conflict.code,
    error: conflict.message,
    issues: [
      ...(conflict.issues ?? []),
      { key: "ACME-6", relation: "descendant", status: "todo", title: "Open grandchild" },
    ],
  });
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(below),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
  });
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    const listed = within(question()).getByRole("list", { name: "Issues that stop this change" });
    expect(
      within(listed)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual([
      "ACME-5 Child in work (child, Todo)",
      "ACME-6 Open grandchild (below ACME-4, Todo)",
    ]);
    await waitFor(() => expect(choice("Move them with it")).not.toHaveAttribute("aria-disabled"));
    expect(choice("Move them with it")).toBeEnabled();
    expect(
      within(question()).queryByRole("button", { name: "Unlink them" })
    ).not.toBeInTheDocument();
    expect(requests(statusChanges)).toEqual([
      "dry run of done with no option",
      "dry run of done with include_children",
    ]);
  } finally {
    surface.unmount();
  }
});

const otherRefusals: readonly [string, () => ApiError][] = [
  ["409 ISSUE_CHANGED", () => fixtureRefusal("stale")],
  [
    "400 INVALID_STATUS",
    () =>
      new ApiError(400, {
        changed: [],
        code: "INVALID_STATUS",
        error: "status is not in the Legion lifecycle",
      }),
  ],
];

for (const [name, refusal] of otherRefusals) {
  test(`checking: the dry run answers ${name}, so nothing is written, the refusal shows and the status goes back`, async () => {
    const answer = refusal();
    answerBy({ "dry run of done with no option": refuse(answer) });
    const surface = renderSurface();
    try {
      const move = closeAcme4();
      const { ended } = await surface.start(move);
      expect(await ended).toEqual({ kind: "refused", refusal: answer });
      expect(screen.getByRole("alert")).toHaveTextContent(
        `Couldn't change the status of ACME-4 — ${answer.message}`
      );
      expect(pendingStatus()).toHaveTextContent("");
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(move.patch).not.toHaveBeenCalled();
    } finally {
      surface.unmount();
    }
  });
}

test("checking: the dry run answers no route after the client's retries, so nothing is written and the status goes back", async () => {
  jest.useFakeTimers();
  const attempts: string[] = [];
  answerRequests(
    http.post("/api/v1/issues/:key/status-change", ({ params }) => {
      attempts.push(String(params.key));
      return Response.json(
        {
          code: "NOT_FOUND",
          error: "no route for POST /api/v1/issues/ACME-4/status-change",
        },
        { status: 404 }
      );
    })
  );
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    await tick(10_000);
    expect(attempts).toEqual(["ACME-4", "ACME-4", "ACME-4", "ACME-4"]);
    expect(await ended).toMatchObject({ kind: "refused" });
    expect(screen.getByRole("alert")).toHaveTextContent(NO_ROUTE_ROLLING_RELEASE_MESSAGE);
    expect(pendingStatus()).toHaveTextContent("");
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    realClock();
    surface.unmount();
  }
});

const acme4WithOpenChild: Pick<IssueDetails, "children"> = {
  children: [
    {
      active_at: "2026-09-09T00:00:00Z",
      blockers: [],
      external_links: [],
      key: "ACME-5",
      status: "todo",
      subtree_done: 0,
      subtree_total: 1,
      title: "Child in work",
    },
  ],
};

test("idle: only a close of an issue with an open child is one the page checks first", () => {
  const children = (status: string) =>
    (acme4WithOpenChild.children ?? []).map((child) => ({ ...child, status }));
  const counted = (done: number, total: number) => ({
    progress: { children: { done, total }, tasks: null },
  });
  expect({
    issue: {
      "close over an open child": issueClosesOverOpenChild(acme4WithOpenChild, "done"),
      "backlog over an open child": issueClosesOverOpenChild(acme4WithOpenChild, "backlog"),
      "in progress over an open child": issueClosesOverOpenChild(acme4WithOpenChild, "in_progress"),
      "close over a done child": issueClosesOverOpenChild({ children: children("done") }, "done"),
      "close with no child": issueClosesOverOpenChild({ children: [] }, "done"),
    },
    card: {
      "close over an open child": cardClosesOverOpenChild(counted(0, 1), "done"),
      "backlog over an open child": cardClosesOverOpenChild(counted(0, 1), "backlog"),
      "close over a done child": cardClosesOverOpenChild(counted(1, 1), "done"),
      "close with no count": cardClosesOverOpenChild(
        { progress: { children: null, tasks: null } },
        "done"
      ),
    },
  }).toEqual({
    issue: {
      "close over an open child": true,
      "backlog over an open child": false,
      "in progress over an open child": false,
      "close over a done child": false,
      "close with no child": false,
    },
    card: {
      "close over an open child": true,
      "backlog over an open child": false,
      "close over a done child": false,
      "close with no count": false,
    },
  });
});

function CloseFromTheCache({ patch }: { patch: () => void }): ReactNode {
  const parentStatus = useParentStatusMove();
  const issue = useQuery<Pick<IssueDetails, "children">>({
    queryFn: skipToken,
    queryKey: ["issue", "ACME-4"],
  }).data;
  if (issue === undefined) return null;
  const refusable = issueClosesOverOpenChild(issue, "done");
  return (
    <>
      <output aria-label="Closes over an open child">{refusable ? "yes" : "no"}</output>
      <button
        onClick={() => void parentStatus.move({ key: "ACME-4", patch, refusable, status: "done" })}
        type="button"
      >
        Close ACME-4
      </button>
      {parentStatus.question === undefined ? null : (
        <ParentStatusDialog question={parentStatus.question} />
      )}
    </>
  );
}

test("checking: a live event changes the issue, and the dry run's answer is still used", async () => {
  const held = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerBy({
    "dry run of done with no option": () => held.promise,
    "dry run of done with include_children": never,
    "dry run of done with unlink_children": never,
  });
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  client.setQueryData(["issue", "ACME-4"], acme4WithOpenChild);
  const patch = mock(() => {});
  const user = userEvent.setup();
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <CloseFromTheCache patch={patch} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const refusable = () => screen.getByRole("status", { name: "Closes over an open child" });
  try {
    await user.click(screen.getByRole("button", { name: "Close ACME-4" }));
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    act(() => {
      client.setQueryData(["issue", "ACME-4"], {
        ...acme4WithOpenChild,
        children: (acme4WithOpenChild.children ?? []).map((child) => ({
          ...child,
          status: "done",
        })),
      });
    });
    expect(refusable()).toHaveTextContent("no");
    await act(async () => {
      held.reject(fixtureRefusal("conflict"));
      await settle();
    });
    expect(question()).toBeInTheDocument();
    expect(requests(statusChanges)).toEqual([
      "dry run of done with no option",
      "dry run of done with include_children",
      "dry run of done with unlink_children",
    ]);
    expect(patch).not.toHaveBeenCalled();
    await user.click(choice("Cancel"));
    await user.click(screen.getByRole("button", { name: "Close ACME-4" }));
    expect(patch).toHaveBeenCalledTimes(1);
    expect(requests(statusChanges)).toHaveLength(3);
  } finally {
    view.unmount();
  }
});

test("asking: a choice's dry run answers, and the choice lists its changes and can be confirmed", async () => {
  answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    const changes = within(question()).getByRole("list", {
      name: "What Move them with it changes",
    });
    expect(
      within(changes)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual([
      "ACME-6: Done, under ACME-5",
      "ACME-5: Done, under ACME-4",
      "ACME-4: Done, no parent",
    ]);
    expect(choice("Move them with it")).not.toHaveAttribute("aria-disabled");
    expect(choice("Move them with it")).toBeEnabled();
  } finally {
    surface.unmount();
  }
});

test("asking: a choice whose dry run is still out cannot be confirmed yet", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    const unlink = choice("Unlink them");
    expect(unlink).toHaveAttribute("aria-disabled", "true");
    expect(within(question()).getByText("Checking what this changes…")).toBeInTheDocument();
    expect(unlink).toHaveAttribute("aria-busy", "true");
    expect(unlink).toHaveAccessibleDescription(/ Checking what this changes…$/);
    act(() => unlink.focus());
    await user.keyboard("{Enter}");
    await user.click(unlink);
    expect(unlink).toHaveFocus();
    expect(requests(statusChanges)).not.toContain("write of done with unlink_children");
    expect(question()).toBeInTheDocument();
    expect(await tabComesBackTo(user, unlink)).toBe(false);
    expect(await tabComesBackTo(user, choice("Move them with it"))).toBe(true);
  } finally {
    surface.unmount();
  }
});

test("asking: a choice whose dry run is refused is held and gives that refusal as its reason", async () => {
  const refusal = fixtureRefusal("stale");
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": refuse(refusal),
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    const unlink = choice("Unlink them");
    await waitFor(() => expect(unlink).toHaveAttribute("title", refusal.message));
    expect(unlink).toHaveAttribute("aria-disabled", "true");
    expect(unlink).not.toHaveAttribute("aria-busy");
    expect(unlink.getAttribute("aria-describedby")?.split(" ")).toHaveLength(2);
    expect(unlink.getAttribute("aria-describedby")?.split(" ")[1]).toBe(
      screen.getByText(refusal.message).id
    );
    act(() => unlink.focus());
    await user.keyboard("{Enter}");
    await user.click(unlink);
    expect(unlink).toHaveFocus();
    expect(requests(statusChanges)).not.toContain("write of done with unlink_children");
    expect(await tabComesBackTo(user, unlink)).toBe(false);
  } finally {
    surface.unmount();
  }
});

const closes: readonly [string, (user: UserEvent) => Promise<void>][] = [
  ["Keep as it is", (user) => user.click(choice("Keep as it is"))],
  ["Cancel", (user) => user.click(choice("Cancel"))],
  ["Escape", (user) => user.keyboard("{Escape}")],
];

for (const [name, close] of closes) {
  test(`asking: ${name} closes the question, writes nothing and puts the status back`, async () => {
    const statusChanges = answerBy({
      "dry run of done with no option": refuse(fixtureRefusal("conflict")),
      "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
      "dry run of done with unlink_children": never,
    });
    const user = userEvent.setup();
    const surface = renderSurface();
    try {
      const move = closeAcme4();
      const { ended } = await surface.start(move);
      await close(user);
      expect(await ended).toEqual({ kind: "kept" });
      expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
      expect(pendingStatus()).toHaveTextContent("");
      expect(requests(statusChanges).filter((request) => request.startsWith("write"))).toEqual([]);
      expect(move.patch).not.toHaveBeenCalled();
    } finally {
      surface.unmount();
    }
  });
}

test("asking: a navigation closes the question, writes nothing and puts the status back", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    expect(question()).toBeInTheDocument();
    surface.navigate("/issues/ACME-5");
    expect(await ended).toEqual({ kind: "kept" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(pendingStatus()).toHaveTextContent("");
    expect(requests(statusChanges).filter((request) => request.startsWith("write"))).toEqual([]);
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("asking: the surface going away ends the move as kept, and writes nothing", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": never,
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    expect(question()).toBeInTheDocument();
    surface.unmount();
    expect(await ended).toEqual({ kind: "kept" });
    expect(requests(statusChanges).filter((request) => request.startsWith("write"))).toEqual([]);
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

function holdTheDryRun(answer: () => Promise<StatusChangeAnswer>) {
  const held = Promise.withResolvers<void>();
  const statusChanges = answerBy({
    "dry run of done with no option": async () => {
      await held.promise;
      return answer();
    },
  });
  return { answerNow: () => held.resolve(), statusChanges };
}

test("checking: a dry run answered 200 once the surface has gone still sends the PATCH, once", async () => {
  const { answerNow, statusChanges } = holdTheDryRun(async () => fixtureAnswer("dry-run"));
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    surface.unmount();
    answerNow();
    expect(await ended).toEqual({ kind: "patched" });
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    expect(move.patch).toHaveBeenCalledTimes(1);
  } finally {
    surface.unmount();
  }
});

test("checking: a dry run answered 409 PARENT_STATUS_CONFLICT once the surface has gone ends the move as kept, and writes nothing", async () => {
  const { answerNow, statusChanges } = holdTheDryRun(refuse(fixtureRefusal("conflict")));
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    const { ended } = await surface.start(move);
    surface.unmount();
    answerNow();
    expect(await ended).toEqual({ kind: "kept" });
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("idle: a PATCH refused under the rule once the surface has gone asks nothing", async () => {
  const statusChanges = answerStatusChanges();
  const surface = renderSurface();
  try {
    const { ask } = surface.hook();
    surface.unmount();
    expect(await ask({ key: "ACME-4", status: "done" }, fixtureRefusal("conflict"))).toEqual({
      kind: "kept",
    });
    expect(statusChanges).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("asking: a choice confirmed sends the status change with that option", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": never,
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    const move = closeAcme4();
    await surface.start(move);
    await user.click(choice("Move them with it"));
    await waitFor(() =>
      expect(statusChanges).toHaveBeenLastCalledWith(
        "ACME-4",
        { include_children: true, status: "done" },
        keyedAttempt
      )
    );
    expect(heldNotDisabled(choice("Saving…") as HTMLButtonElement, "Saving…")).toBe(true);
    for (const name of ["Keep as it is", "Cancel"]) {
      const closer = choice(name);
      expect(heldNotDisabled(closer as HTMLButtonElement, name)).toBe(true);
      expect(closer).toHaveAttribute("aria-busy", "true");
      act(() => closer.focus());
      await user.keyboard("{Enter}");
      await user.click(closer);
      expect(closer).toHaveFocus();
    }
    expect(question()).toBeInTheDocument();
    expect(move.patch).not.toHaveBeenCalled();
  } finally {
    surface.unmount();
  }
});

test("a choice keeps the focus while its move runs and after the move is refused", async () => {
  const answer = Promise.withResolvers<StatusChangeAnswer>();
  const refusal = fixtureRefusal("stale");
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": async () => fixtureAnswer("dry-run"),
    "write of done with include_children": () => answer.promise,
  });
  const sent = () =>
    requests(statusChanges).filter((request) => request.startsWith("write")).length;
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    const name = "Move them with it";
    await surface.start(closeAcme4());
    const pressed = choice(name) as HTMLButtonElement;
    const sibling = choice("Unlink them") as HTMLButtonElement;
    try {
      await pressHeld(user, pressed, { name, sent });
      expect(pressed).toHaveAccessibleName("Saving…");
      expect(heldNotDisabled(sibling, "Unlink them")).toBe(true);
    } finally {
      await act(async () => {
        if (sent() > 0) answer.reject(refusal);
        await settle();
      });
    }
    const alert = await within(question()).findByRole("alert");
    expect(alert).toHaveTextContent(refusal.message);
    expect(pressed).toHaveFocus();
    expect(pressed).toHaveAccessibleName(name);
    expect(heldNotDisabled(pressed, name)).toBe(true);
    expect(heldNotDisabled(sibling, "Unlink them")).toBe(true);
    for (const each of [pressed, sibling]) {
      expect(each.getAttribute("aria-describedby")?.split(" ")[1]).toBe(alert.id);
      expect(each).toHaveAttribute("title", refusal.message);
      expect(each).not.toHaveAttribute("aria-busy");
    }
    await user.keyboard("{Enter}");
    expect(sent()).toBe(1);
    expect(await tabComesBackTo(user, pressed)).toBe(true);
    expect(await tabComesBackTo(user, sibling)).toBe(true);
  } finally {
    surface.unmount();
  }
});

// If this test fails because it is brittle, delete it.
test("writing: answered 200, the question closes and each changed issue and the list are read again", async () => {
  const answer = fixtureAnswer("changed");
  answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": async () => answer,
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  const invalidated = spyOn(surface.client, "invalidateQueries");
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    expect(await ended).toEqual({ answer, kind: "changed" });
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(pendingStatus()).toHaveTextContent("");
    const changed = (answer.changed ?? []).map(({ key }) => ["issue", key]);
    expect(changed).not.toEqual([]);
    expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
      ...changed,
      ["issues"],
    ]);
  } finally {
    invalidated.mockRestore();
    surface.unmount();
  }
});

test("writing: answered 409 PARENT_STATUS_CONFLICT with what changed, the question names it and the new conflict, and checks each choice again", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": refuse(fixtureRefusal("conflict-midway")),
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    const made = await within(question()).findByRole("list", { name: "Changes already made" });
    expect(
      within(made)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["ACME-8: Done, under ACME-7"]);
    const listed = within(question()).getByRole("list", { name: "Issues that stop this change" });
    expect(
      within(listed)
        .getAllByRole("listitem")
        .map((item) => item.textContent)
    ).toEqual(["ACME-10 Filed between two steps (child, Triage)"]);
    await waitFor(() => expect(choice("Move them with it")).not.toHaveAttribute("aria-disabled"));
    expect(choice("Move them with it")).toBeEnabled();
    expect(requests(statusChanges)).toEqual([
      "dry run of done with no option",
      "dry run of done with include_children",
      "dry run of done with unlink_children",
      "write of done with include_children",
      "dry run of done with include_children",
      "dry run of done with unlink_children",
    ]);
  } finally {
    surface.unmount();
  }
});

test("writing: answered another refusal, the question shows it, writes nothing more, and Cancel closes it", async () => {
  const refusal = fixtureRefusal("stale");
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
    "write of done with include_children": refuse(refusal),
  });
  const user = userEvent.setup();
  const surface = renderSurface();
  try {
    const { ended } = await surface.start(closeAcme4());
    await user.click(choice("Move them with it"));
    expect(await within(question()).findByRole("alert")).toHaveTextContent(refusal.message);
    expect(
      heldNotDisabled(choice("Move them with it") as HTMLButtonElement, "Move them with it")
    ).toBe(true);
    await user.click(choice("Move them with it"));
    expect(requests(statusChanges).filter((request) => request.startsWith("write"))).toEqual([
      "write of done with include_children",
    ]);
    await user.click(choice("Cancel"));
    expect(await ended).toEqual({ kind: "kept" });
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  } finally {
    surface.unmount();
  }
});

test.each(lateEndings)(
  "writing: a status change %s says that it may have been made, and the issues are read again",
  async (_ending, { stopped }) => {
    answerBy({
      "dry run of done with no option": refuse(fixtureRefusal("conflict")),
      "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
      "dry run of done with unlink_children": never,
      "write of done with include_children": () => Promise.reject(stopped),
    });
    const surface = renderSurface();
    const invalidated = spyOn(surface.client, "invalidateQueries");
    try {
      await surface.start(closeAcme4());
      await userEvent.setup().click(choice("Move them with it"));
      expect((await within(question()).findByRole("alert")).textContent).toBe(
        stoppedWriteNote("this status change", "made", {
          anew: "The page reads the issues again.",
          stopped,
        })
      );
      expect(invalidated.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
        ["issue"],
        ["issues"],
      ]);
    } finally {
      invalidated.mockRestore();
      surface.unmount();
    }
  }
);

test("idle: a PATCH answered 409 PARENT_STATUS_CONFLICT opens the question as a 409 dry run does", async () => {
  const statusChanges = answerBy({
    "dry run of done with include_children": async () => fixtureAnswer("dry-run"),
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    await act(async () => {
      void surface.hook().ask({ key: "ACME-4", status: "done" }, fixtureRefusal("conflict"));
      await settle();
    });
    expect(within(question()).getByText("ACME-5")).toBeInTheDocument();
    expect(choice("Move them with it")).not.toHaveAttribute("aria-disabled");
    expect(choice("Move them with it")).toBeEnabled();
    expect(pendingStatusBehind()).toHaveTextContent("done");
    expect(requests(statusChanges)).toEqual([
      "dry run of done with include_children",
      "dry run of done with unlink_children",
    ]);
  } finally {
    surface.unmount();
  }
});

test("checking: a second move while one is checking shows at once, and goes once the first has made its write", async () => {
  const first = Promise.withResolvers<StatusChangeAnswer>();
  const statusChanges = answerBy({
    "dry run of done with no option": () => first.promise,
  });
  const surface = renderSurface();
  try {
    const closing = closeAcme4();
    const { ended: closed } = await surface.start(closing);
    const shelving = { ...closeAcme4(), refusable: false, status: "backlog" };
    const { ended: shelved } = await surface.start(shelving);
    expect(pendingStatus()).toHaveTextContent("backlog");
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    expect(shelving.patch).not.toHaveBeenCalled();
    await act(async () => {
      first.resolve(fixtureAnswer("dry-run"));
      expect(await closed).toEqual({ kind: "patched" });
      expect(await shelved).toEqual({ kind: "patched" });
    });
    expect(requests(statusChanges)).toEqual(["dry run of done with no option"]);
    expect(closing.patch.mock.invocationCallOrder[0]).toBeLessThan(
      shelving.patch.mock.invocationCallOrder[0] ?? 0
    );
    expect(pendingStatus()).toHaveTextContent("");
  } finally {
    surface.unmount();
  }
});

test("asking: a second move while the question is open does nothing", async () => {
  const statusChanges = answerBy({
    "dry run of done with no option": refuse(fixtureRefusal("conflict")),
    "dry run of done with include_children": never,
    "dry run of done with unlink_children": never,
  });
  const surface = renderSurface();
  try {
    await surface.start(closeAcme4());
    expect(question()).toBeInTheDocument();
    const second = { ...closeAcme4(), status: "backlog" };
    expect(await (await surface.start(second)).ended).toEqual({ kind: "busy" });
    expect(requests(statusChanges)).toEqual([
      "dry run of done with no option",
      "dry run of done with include_children",
      "dry run of done with unlink_children",
    ]);
    expect(second.patch).not.toHaveBeenCalled();
    expect(pendingStatusBehind()).toHaveTextContent("done");
  } finally {
    surface.unmount();
  }
});
