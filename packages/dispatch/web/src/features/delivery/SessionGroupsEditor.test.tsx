import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { jump, realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { seedDeliveryReads } from "../../__tests__/live-socket-harness";
import { answerStatesRequests, seedChunk } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { deliveryTimelineQuery } from "../../api/queries";
import type { Agent, DeliverySessionGroup, DeliveryTimelineWithMeasures } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { namesValues } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SEND_DEADLINE_MS, stoppedWriteNote } from "../writes/keyed-write";
import { SessionGroupsEditor } from "./SessionGroupsEditor";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const crew: DeliverySessionGroup = {
  created_at: "2026-10-11T00:00:00Z",
  created_by: { id: "alice@example.com", kind: "user" },
  id: "11111111-1111-1111-1111-111111111111",
  name: "Release crew",
  sessions: ["s2", "s9"],
  updated_at: "2026-10-11T00:00:00Z",
  updated_by: { id: "alice@example.com", kind: "user" },
};

const titles = { s1: "Planner one", s2: "Planner two", s3: "Reviewer" };
const counts = { s1: 3, s2: 2, s3: 1 };

interface DrawnEditor {
  readonly draw: (groups: readonly DeliverySessionGroup[]) => void;
  readonly queryClient: QueryClient;
}

function renderEditor(
  groups: readonly DeliverySessionGroup[] = [],
  values: {
    agents?: readonly Agent[];
    titles?: Readonly<Record<string, string>>;
    counted?: boolean;
    counts?: Readonly<Record<string, number>>;
    inMain?: boolean;
  } = {}
): DrawnEditor {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const listed = values.agents ?? [];
  seedChunk(
    queryClient,
    namesValues({ sessions: listed.map((agent) => agent.session_id) }),
    listed
  );
  answerStatesRequests(listed);
  const editor = (shown: readonly DeliverySessionGroup[]) => {
    const drawn = (
      <SessionGroupsEditor
        counted={values.counted}
        counts={values.counts ?? counts}
        groups={shown}
        onClose={() => {}}
        titles={values.titles ?? titles}
      />
    );
    return (
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>{values.inMain ? <main>{drawn}</main> : drawn}</KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  };
  const view = render(editor(groups));
  return { draw: (next) => view.rerender(editor(next)), queryClient };
}

function seedTimeline(queryClient: QueryClient, groups: readonly DeliverySessionGroup[]) {
  const timeline = deliveryTimelineQuery({ kind: "timeline", window: { preset: 28 }, query: "" });
  queryClient.getQueryCache().build(queryClient, {
    gcTime: Number.POSITIVE_INFINITY,
    meta: timeline.meta,
    queryKey: timeline.queryKey,
  });
  queryClient.setQueryData(timeline.queryKey, {
    session_groups: [...groups],
  } as unknown as DeliveryTimelineWithMeasures);
  return timeline.queryKey;
}

test("it lists the window's sessions busiest first, each with its title, count and group", () => {
  renderEditor([crew]);
  try {
    const rows = within(screen.getByRole("list", { name: "Sessions in this window" })).getAllByRole(
      "listitem"
    );
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining("Planner one"),
      expect.stringContaining("Planner two"),
      expect.stringContaining("Reviewer"),
    ]);
    expect(rows[0]?.textContent).toContain("3 PRs");
    expect(rows[1]?.textContent).toContain("Release crew");
  } finally {
    cleanup();
  }
});

test("an editor whose counts are not counted lists each session and its group with no count, and draws the counts once they are", () => {
  renderEditor([crew], { counted: false });
  try {
    const rows = within(screen.getByRole("list", { name: "Sessions in this window" })).getAllByRole(
      "listitem"
    );
    const held = rows.map((row) => row.textContent ?? "");
    expect(held).toEqual([
      expect.stringContaining("Planner one"),
      expect.stringContaining("Planner two"),
      expect.stringContaining("Reviewer"),
    ]);
    expect(held.filter((text) => /\b\d+ PRs?\b/u.test(text))).toEqual([]);
    expect(held[1]).toContain("Release crew");
    expect(held[1]).not.toContain("·");
    expect(
      rows.flatMap((row) => [...row.children].filter((part) => part.textContent === ""))
    ).toEqual([]);
  } finally {
    cleanup();
  }

  renderEditor([crew], { counted: true });
  try {
    const rows = within(screen.getByRole("list", { name: "Sessions in this window" })).getAllByRole(
      "listitem"
    );
    expect(rows.map((row) => row.textContent)).toEqual([
      expect.stringContaining("3 PRs"),
      expect.stringContaining("2 PRs · Release crew"),
      expect.stringContaining("1 PR"),
    ]);
  } finally {
    cleanup();
  }
});

test("each session's checkbox is named by its agent, with its live link beside the label", () => {
  renderEditor([]);
  try {
    const checkbox = screen.getByRole("checkbox", { name: "Planner one" });
    const label = checkbox.closest("label");
    expect(label?.getAttribute("title")).toBe("Planner one (s1)");
    const live = screen.getByRole("link", { name: "Open live conversation with Planner one" });
    expect(live).toHaveAttribute("href", "/agents/s1/live");
    expect(label?.contains(live)).toBe(false);
    expect(live.closest("[data-agent-name]")?.getAttribute("data-agent-name")).toBe("s1");
  } finally {
    cleanup();
  }
});

test("a session reads by its registry title, else its stored title, else its short id", () => {
  renderEditor([], {
    agents: [
      {
        capabilities: [],
        dir: "/home/alice/legion",
        held_reason: null,
        host: "devbox-alice",
        last_activity: null,
        last_seen: 1,
        machine_id: "devbox-alice",
        open_asks: 0,
        roles: [],
        session_id: "s1",
        state: "running",
        title: "Planner renamed",
      },
    ],
    titles: { s1: "Planner one", s2: "Planner two", s3: "s3" },
  });
  try {
    expect(screen.getByRole("checkbox", { name: "Planner renamed" })).toBeDefined();
    expect(screen.getByRole("checkbox", { name: "Planner two" })).toBeDefined();
    expect(screen.getByRole("checkbox", { name: "session:s3…" })).toBeDefined();
  } finally {
    cleanup();
  }
});

test("create: two selected sessions and a name become a group; the live views hear of it from Dispatch, and only the reads that are not live read again", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createDeliverySessionGroup").mockResolvedValue(crew);
  const { queryClient } = renderEditor();
  const reads = seedDeliveryReads(queryClient);
  try {
    await user.click(screen.getByRole("checkbox", { name: "Planner one" }));
    await user.click(screen.getByRole("checkbox", { name: "Reviewer" }));
    await user.click(screen.getByLabelText("New group name"));
    await user.paste("Release crew");
    await user.click(screen.getByRole("button", { name: "Create group" }));
    await waitFor(() =>
      expect(create).toHaveBeenCalledWith(
        { name: "Release crew", sessions: ["s1", "s3"] },
        keyedAttempt
      )
    );
    await waitFor(() => expect(queryClient.getQueryState(reads.run)?.isInvalidated).toBe(true));
    expect(queryClient.getQueryState(reads.live)?.isInvalidated).toBe(false);
  } finally {
    cleanup();
    create.mockRestore();
  }
});

test("rename, add, remove and delete each write their one change", async () => {
  const user = userEvent.setup();
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue(crew);
  const remove = spyOn(api, "deleteDeliverySessionGroup").mockResolvedValue(undefined);
  const { draw, queryClient } = renderEditor([crew]);
  const drawn = async (next: DeliverySessionGroup) => {
    await waitFor(() => expect(queryClient.isMutating()).toBe(0));
    draw([next]);
    return screen.getByRole("group", { name: next.name });
  };
  try {
    let group = screen.getByRole("group", { name: "Release crew" });
    const name = within(group).getByLabelText("Name");
    await user.clear(name);
    await user.click(name);
    await user.paste("Ship crew");
    await user.click(within(group).getByRole("button", { name: "Rename" }));
    await waitFor(() =>
      expect(update).toHaveBeenLastCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-11T00:01:00Z" };
    group = await drawn(renamed);

    await user.click(screen.getByRole("checkbox", { name: "Reviewer" }));
    await user.click(within(group).getByRole("button", { name: "Add selected" }));
    await waitFor(() =>
      expect(update).toHaveBeenLastCalledWith(crew.id, { add: ["s3"] }, keyedAttempt)
    );
    const added = { ...renamed, sessions: ["s2", "s9", "s3"], updated_at: "2026-10-11T00:02:00Z" };
    group = await drawn(added);

    await user.click(within(group).getByRole("button", { name: "Remove Planner two" }));
    await waitFor(() =>
      expect(update).toHaveBeenLastCalledWith(crew.id, { remove: ["s2"] }, keyedAttempt)
    );
    group = await drawn({ ...added, sessions: ["s9", "s3"], updated_at: "2026-10-11T00:03:00Z" });

    await user.click(within(group).getByRole("button", { name: "Delete group" }));
    await waitFor(() => expect(remove).toHaveBeenCalledWith(crew.id, keyedAttempt));
  } finally {
    cleanup();
    update.mockRestore();
    remove.mockRestore();
  }
});

test("a change the reader stopped says it may have been saved, not that it failed", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const remove = spyOn(api, "deleteDeliverySessionGroup").mockRejectedValue(
    new NetworkError("/api/v1/delivery/session-groups", new TypeError("Failed to fetch"))
  );
  const { queryClient } = renderEditor([crew]);
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(within(group).getByRole("button", { name: "Delete group" }));
    await stopTheLateWrite(queryClient);
    expect(screen.getByRole("alert").textContent).toBe(
      stoppedWriteNote("the deletion of the group Release crew", "saved", {
        anew: "Making it again sends it as a new write.",
      })
    );
  } finally {
    realClock();
    cleanup();
    queryClient.clear();
    remove.mockRestore();
  }
});

test("group actions are held while a save is pending", async () => {
  const user = userEvent.setup();
  let settle: (value: DeliverySessionGroup) => void = () => {};
  const pending = new Promise<DeliverySessionGroup>((resolve) => {
    settle = resolve;
  });
  const update = spyOn(api, "updateDeliverySessionGroup").mockImplementation(() => pending);
  renderEditor([crew]);
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(screen.getByRole("checkbox", { name: "Reviewer" }));
    const name = within(group).getByLabelText("Name");
    await user.clear(name);
    await user.click(name);
    await user.paste("Ship crew");
    await user.click(within(group).getByRole("button", { name: "Rename" }));
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );

    for (const name of ["Rename", "Add selected", "Remove Planner two", "Delete group"]) {
      const button = within(group).getByRole("button", { name }) as HTMLButtonElement;
      expect(`${name}: ${button.getAttribute("aria-disabled")} ${button.disabled}`).toBe(
        `${name}: true false`
      );
    }
    settle(crew);
  } finally {
    cleanup();
    update.mockRestore();
  }
});

function groupButtons(group: HTMLElement): HTMLButtonElement[] {
  return ["Remove Planner two", "Delete group"].map(
    (name) => within(group).getByRole("button", { name }) as HTMLButtonElement
  );
}

function named(element: Element | null): string {
  if (element === null || element === document.body) return "the body";
  return element.getAttribute("aria-label") ?? element.textContent?.trim() ?? element.tagName;
}

test("a group's buttons stay held after its write lands, until the live update carrying it is drawn", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const removed = { ...crew, sessions: ["s9"], updated_at: "2026-10-11T00:01:00Z" };
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const { draw, queryClient } = renderEditor([crew]);
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(within(group).getByRole("button", { name: "Remove Planner two" }));
    expect(update).toHaveBeenCalledWith(crew.id, { remove: ["s2"] }, keyedAttempt);
    await act(async () => answer.resolve(removed));
    await jump(1_000);
    expect(queryClient.isMutating()).toBe(0);
    for (const button of groupButtons(group))
      expect(button).toHaveAttribute("aria-disabled", "true");

    draw([removed]);
    expect(screen.getByRole("group", { name: "Release crew" })).toBe(group);
    expect(within(group).queryByRole("button", { name: "Remove Planner two" })).toBeNull();
    expect(within(group).getByRole("button", { name: "Delete group" })).not.toHaveAttribute(
      "aria-disabled"
    );
  } finally {
    realClock();
    cleanup();
    update.mockRestore();
  }
});

test("a group's buttons held for a live update that never comes are free again at the write deadline", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const { queryClient } = renderEditor([crew]);
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(within(group).getByRole("button", { name: "Remove Planner two" }));
    expect(update).toHaveBeenCalledWith(crew.id, { remove: ["s2"] }, keyedAttempt);
    await act(async () => answer.resolve(crew));
    await jump(0);
    expect(queryClient.isMutating()).toBe(0);
    await jump(SEND_DEADLINE_MS - 1_000);
    for (const button of groupButtons(group))
      expect(button).toHaveAttribute("aria-disabled", "true");
    await jump(1_000);
    for (const button of groupButtons(group)) expect(button).not.toHaveAttribute("aria-disabled");
  } finally {
    realClock();
    cleanup();
    update.mockRestore();
  }
});

test("a group's write whose live update never comes says why on its card at the write deadline, until the update is drawn", async () => {
  jest.useFakeTimers();
  const user = userOnFakeClock();
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const { draw } = renderEditor([crew]);
  const why = "Couldn't load the session groups. Dispatch did not answer within 30 seconds.";
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(within(group).getByRole("button", { name: "Remove Planner two" }));
    await act(async () => answer.resolve(crew));
    await jump(SEND_DEADLINE_MS - 1_000);
    expect(within(group).queryByRole("alert")).toBeNull();

    await jump(1_000);
    for (const button of groupButtons(group)) expect(button).not.toHaveAttribute("aria-disabled");
    expect(
      within(group).queryByRole("alert")?.textContent,
      "the card let its buttons go at the deadline and said nothing of the update it waited for"
    ).toBe(why);

    draw([{ ...crew, sessions: ["s9"], updated_at: "2026-10-11T00:01:00Z" }]);
    expect(within(group).queryByRole("alert")).toBeNull();
  } finally {
    realClock();
    cleanup();
    update.mockRestore();
  }
});

async function landAndDraw(
  pressed: HTMLButtonElement,
  next: readonly DeliverySessionGroup[],
  editor: DrawnEditor
): Promise<void> {
  await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
  await afterFrameAndTasks();
  expect(pressed).toHaveAttribute("aria-disabled", "true");
  expect(pressed.disabled).toBe(false);
  expect(named(document.activeElement)).toBe(named(pressed));
  editor.draw(next);
  await afterFrameAndTasks();
}

test("Rename pressed keeps the focus through its write, and once the live update draws the renamed group", async () => {
  const user = userEvent.setup();
  const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-11T00:01:00Z" };
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const restoreFocus = emulateChromiumFocusFixup();
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const name = within(group).getByLabelText("Name") as HTMLInputElement;
    await user.clear(name);
    await user.click(name);
    await user.paste(" Ship crew ");
    const rename = within(group).getByRole("button", { name: "Rename" }) as HTMLButtonElement;
    await user.click(rename);
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    await afterFrameAndTasks();
    expect(named(document.activeElement)).toBe("Rename");
    expect(rename).toHaveAttribute("aria-disabled", "true");
    await act(async () => answer.resolve(renamed));
    await landAndDraw(rename, [renamed], editor);

    expect(named(document.activeElement)).toBe("Rename");
    expect(rename).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("group", { name: "Ship crew" })).toBe(group);
    expect(name.value).toBe("Ship crew");
  } finally {
    restoreFocus();
    cleanup();
    update.mockRestore();
  }
});

test("Add selected keeps the focus once the live update draws the group with the sessions added", async () => {
  const user = userEvent.setup();
  const added = { ...crew, sessions: ["s2", "s9", "s3"], updated_at: "2026-10-11T00:01:00Z" };
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue(added);
  const restoreFocus = emulateChromiumFocusFixup();
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    await user.click(screen.getByRole("checkbox", { name: "Reviewer" }));
    const add = within(group).getByRole("button", { name: "Add selected" }) as HTMLButtonElement;
    await user.click(add);
    await landAndDraw(add, [added], editor);

    expect(named(document.activeElement)).toBe("Add selected");
    expect(add).toHaveAttribute("aria-disabled", "true");
    expect(screen.getByRole("group", { name: "Release crew" })).toBe(group);
    expect(within(group).getByRole("link", { name: "Reviewer" })).toBeDefined();
  } finally {
    restoreFocus();
    cleanup();
    update.mockRestore();
  }
});

test("a member's Remove keeps the focus, held, until the live update that takes it away with its member is drawn, and the card stays", async () => {
  const user = userEvent.setup();
  const removed = { ...crew, sessions: ["s9"], updated_at: "2026-10-11T00:01:00Z" };
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue(removed);
  const restoreFocus = emulateChromiumFocusFixup();
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const remove = within(group).getByRole("button", {
      name: "Remove Planner two",
    }) as HTMLButtonElement;
    await user.click(remove);
    await landAndDraw(remove, [removed], editor);

    expect(screen.getByRole("group", { name: "Release crew" })).toBe(group);
  } finally {
    restoreFocus();
    cleanup();
    update.mockRestore();
  }
});

test("Delete group of the only group keeps the focus, held, until its live update takes the card away, and Create group stays held", async () => {
  const user = userEvent.setup();
  const remove = spyOn(api, "deleteDeliverySessionGroup").mockResolvedValue(undefined);
  const restoreFocus = emulateChromiumFocusFixup();
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const deleting = within(group).getByRole("button", {
      name: "Delete group",
    }) as HTMLButtonElement;
    await user.click(deleting);
    await landAndDraw(deleting, [], editor);

    const createGroup = screen.getByRole("button", { name: "Create group" }) as HTMLButtonElement;
    expect(heldNotDisabled(createGroup, "Create group")).toBe(true);
  } finally {
    restoreFocus();
    cleanup();
    remove.mockRestore();
  }
});

test("a Rename by Enter keeps the focus, held, through its write and once its live update is drawn", async () => {
  const user = userEvent.setup();
  const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-11T00:01:00Z" };
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue(renamed);
  const restoreFocus = emulateChromiumFocusFixup();
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const name = within(group).getByLabelText("Name") as HTMLInputElement;
    await user.clear(name);
    await user.click(name);
    await user.paste("Ship crew");
    await user.tab();
    const rename = within(group).getByRole("button", { name: "Rename" }) as HTMLButtonElement;
    expect(rename).toHaveFocus();
    await user.keyboard("{Enter}");
    await landAndDraw(rename, [renamed], editor);
    expect(named(document.activeElement)).toBe("Rename");
    expect(rename).toHaveAttribute("aria-disabled", "true");
  } finally {
    restoreFocus();
    cleanup();
    update.mockRestore();
  }
});

test("a Rename whose live update is drawn before its answer keeps the focus once the answer lands", async () => {
  const user = userEvent.setup();
  const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-11T00:01:00Z" };
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const name = within(group).getByLabelText("Name") as HTMLInputElement;
    await user.clear(name);
    await user.click(name);
    await user.paste("Ship crew");
    const rename = within(group).getByRole("button", { name: "Rename" }) as HTMLButtonElement;
    await user.click(rename);
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    editor.draw([renamed]);
    await act(async () => answer.resolve(renamed));
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    await afterFrameAndTasks();
    expect(named(document.activeElement)).toBe("Rename");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a Rename whose live update comes in the same batch as its answer keeps the focus once both are drawn", async () => {
  const user = userEvent.setup();
  const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-11T00:01:00Z" };
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const editor = renderEditor([crew], { inMain: true });
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    const name = within(group).getByLabelText("Name") as HTMLInputElement;
    await user.clear(name);
    await user.click(name);
    await user.paste("Ship crew");
    await user.click(within(group).getByRole("button", { name: "Rename" }));
    await waitFor(() => expect(update).toHaveBeenCalledTimes(1));
    await act(async () => {
      answer.resolve(renamed);
      for (let turn = 0; turn < 100 && editor.queryClient.isMutating() > 0; turn += 1) {
        await Promise.resolve();
      }
      expect(editor.queryClient.isMutating()).toBe(0);
      editor.draw([renamed]);
    });
    await afterFrameAndTasks();
    expect(named(document.activeElement)).toBe("Rename");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("Create group stays held once its group is made and drawn", async () => {
  const user = userEvent.setup();
  const made: DeliverySessionGroup = {
    ...crew,
    id: "22222222-2222-2222-2222-222222222222",
    name: "Night crew",
    sessions: ["s1"],
  };
  const create = spyOn(api, "createDeliverySessionGroup").mockResolvedValue(made);
  const editor = renderEditor([crew], { inMain: true });
  try {
    await user.click(screen.getByRole("checkbox", { name: "Planner one" }));
    await user.click(screen.getByLabelText("New group name"));
    await user.paste("Night crew");
    await user.click(screen.getByRole("button", { name: "Create group" }));
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    editor.draw([crew, made]);
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Create group" }).getAttribute("aria-disabled")).toBe(
      "true"
    );
  } finally {
    cleanup();
    create.mockRestore();
  }
});

test("Create group keeps the focus while its write is out and once it has emptied the name, and a second press sends nothing", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const create = spyOn(api, "createDeliverySessionGroup").mockReturnValue(answer.promise);
  const stopFocusFixup = emulateChromiumFocusFixup();
  const editor = renderEditor();
  try {
    await user.click(screen.getByRole("checkbox", { name: "Planner one" }));
    await user.click(screen.getByLabelText("New group name"));
    await user.paste("Night crew");
    const button = screen.getByRole("button", { name: "Create group" });
    await pressHeld(user, button, {
      name: "Create group",
      sent: () => create.mock.calls.length,
    });

    await act(async () => answer.resolve({ ...crew, name: "Night crew", sessions: ["s1"] }));
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    expect((screen.getByLabelText("New group name") as HTMLInputElement).value).toBe("");
    expect(named(document.activeElement)).toBe("Create group");
    expect(button.getAttribute("aria-disabled")).toBe("true");
    await user.keyboard("{Enter}");
    await user.click(button);
    expect(create).toHaveBeenCalledTimes(1);
  } finally {
    stopFocusFixup();
    cleanup();
    create.mockRestore();
  }
});

test("group members link to their live conversations, an untitled one by its short id", () => {
  renderEditor([crew]);
  try {
    const group = screen.getByRole("group", { name: "Release crew" });
    expect(within(group).getByRole("link", { name: "Planner two" })).toHaveAttribute(
      "href",
      "/agents/s2/live"
    );
    expect(within(group).getByRole("link", { name: "session:s9…" })).toHaveAttribute(
      "href",
      "/agents/s9/live"
    );
    expect(within(group).getByRole("button", { name: "Remove session:s9…" })).toBeDefined();
  } finally {
    cleanup();
  }
});

test("a group shows ten of its sessions and a +N that shows the rest", async () => {
  const user = userEvent.setup();
  const sessions = Array.from({ length: 12 }, (_, index) => `member-${index + 1}`);
  renderEditor([{ ...crew, sessions }]);
  try {
    const members = within(screen.getByRole("group", { name: "Release crew" })).getByRole("list", {
      name: "Sessions in Release crew",
    });
    const removable = () => within(members).getAllByRole("button", { name: /^Remove / });
    expect(removable()).toHaveLength(10);
    await user.click(within(members).getByRole("button", { name: "+2, show all 12 sessions" }));
    expect(removable()).toHaveLength(12);
  } finally {
    cleanup();
  }
});

test("a group's opened sessions stay open after a member past the tenth is removed", async () => {
  const user = userEvent.setup();
  const sessions = Array.from({ length: 12 }, (_, index) => `member-${index + 1}`);
  const editor = renderEditor([{ ...crew, sessions }]);
  const members = () =>
    within(screen.getByRole("group", { name: "Release crew" })).getByRole("list", {
      name: "Sessions in Release crew",
    });
  try {
    await user.click(within(members()).getByRole("button", { name: "+2, show all 12 sessions" }));
    editor.draw([{ ...crew, sessions: sessions.slice(0, 11), updated_at: "2026-10-12T00:00:00Z" }]);
    expect(within(members()).getAllByRole("button", { name: /^Remove / })).toHaveLength(11);
    expect(within(members()).getByRole("button", { name: "Show fewer sessions" })).toBeDefined();
  } finally {
    cleanup();
  }
});

test("a group's rename draft survives a change to the group, and with no draft the field follows a rename", async () => {
  const user = userEvent.setup();
  const other: DeliverySessionGroup = { ...crew, id: "2", name: "Night crew", sessions: ["s3"] };
  const editor = renderEditor([crew, other]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew");
    editor.draw([
      { ...crew, sessions: ["s1"], updated_at: "2026-10-12T00:00:00Z" },
      { ...other, name: "Day crew", updated_at: "2026-10-12T00:00:00Z" },
    ]);
    expect(nameOf("Release crew").value).toBe("Ship crew");
    expect(nameOf("Day crew").value).toBe("Day crew");
  } finally {
    cleanup();
  }
});

test("a space typed after a group's name stays, so the next word is a word of its own", async () => {
  const user = userEvent.setup();
  renderEditor([{ ...crew, name: "Ship" }]);
  try {
    const name = within(screen.getByRole("group", { name: "Ship" })).getByRole<HTMLInputElement>(
      "textbox",
      { name: "Name" }
    );
    await user.type(name, " ");
    await user.keyboard("crew");
    expect(name.value).toBe("Ship crew");
  } finally {
    cleanup();
  }
});

test("a rename sent with a trailing space follows the group's name once it lands, and then another tab's rename", async () => {
  const user = userEvent.setup();
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue({
    ...crew,
    name: "Ship crew",
  });
  const editor = renderEditor([crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew ");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" }]);
    expect(nameOf("Ship crew").value).toBe("Ship crew");
    editor.draw([{ ...crew, name: "Day crew", updated_at: "2026-10-13T00:00:00Z" }]);
    expect(nameOf("Day crew").value).toBe("Day crew");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a refused rename keeps its trailing space when another tab renames the group to the name it trims to", async () => {
  const user = userEvent.setup();
  const update = spyOn(api, "updateDeliverySessionGroup").mockRejectedValue(
    new ApiError(409, {
      code: "SESSION_GROUP_NAME_TAKEN",
      error: 'the group "Ship crew" already has that name',
    })
  );
  const editor = renderEditor([crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew ");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    expect(
      await screen.findByText(
        `Couldn't save the rename of the group Release crew — the group "Ship crew" already has that name`
      )
    ).toBeDefined();
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" }]);
    expect(nameOf("Ship crew").value).toBe("Ship crew ");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a rename still out keeps its trailing space under another tab's rename to that name, until it lands", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const editor = renderEditor([crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew ");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" }]);
    expect(nameOf("Ship crew").value).toBe("Ship crew ");
    answer.resolve({ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:01Z" });
    await waitFor(() => expect(nameOf("Ship crew").value).toBe("Ship crew"));
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a landed rename whose delta never arrives follows another tab's later rename of the group", async () => {
  const user = userEvent.setup();
  const renamed = { ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" };
  const update = spyOn(api, "updateDeliverySessionGroup").mockResolvedValue(renamed);
  const editor = renderEditor([crew]);
  const timeline = seedTimeline(editor.queryClient, [crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    expect(nameOf("Release crew").value).toBe("Ship crew");
    editor.draw([{ ...crew, name: "Day crew", updated_at: "2026-10-12T00:00:05Z" }]);
    expect(nameOf("Day crew").value).toBe("Day crew");
    expect(editor.queryClient.getQueryData(timeline)?.session_groups).toEqual([renamed]);
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a rename landed with no answer keeps its draft until a version of the group other than the one at its landing arrives", async () => {
  const user = userEvent.setup();
  const update = spyOn(api, "updateDeliverySessionGroup").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" })
  );
  const editor = renderEditor([crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew ");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(nameOf("Release crew").value).toBe("Ship crew ");
    editor.draw([crew]);
    expect(nameOf("Release crew").value).toBe("Ship crew ");
    editor.draw([{ ...crew, name: "Day crew", updated_at: "2026-10-12T00:00:05Z" }]);
    expect(nameOf("Day crew").value).toBe("Day crew");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a rename landed with no answer waits for the read its landing starts, past another tab's rename that arrived while it was out", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<DeliverySessionGroup>();
  const update = spyOn(api, "updateDeliverySessionGroup").mockReturnValue(answer.promise);
  const editor = renderEditor([crew]);
  const nameOf = (group: string) =>
    within(screen.getByRole("group", { name: group })).getByRole<HTMLInputElement>("textbox", {
      name: "Name",
    });
  try {
    await user.clear(nameOf("Release crew"));
    await user.type(nameOf("Release crew"), "Ship crew ");
    await user.click(
      within(screen.getByRole("group", { name: "Release crew" })).getByRole("button", {
        name: "Rename",
      })
    );
    await waitFor(() =>
      expect(update).toHaveBeenCalledWith(crew.id, { name: "Ship crew" }, keyedAttempt)
    );
    editor.draw([{ ...crew, name: "Day crew", updated_at: "2026-10-12T00:00:05Z" }]);
    expect(nameOf("Day crew").value).toBe("Ship crew ");
    answer.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" }));
    await waitFor(() => expect(editor.queryClient.isMutating()).toBe(0));
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(nameOf("Day crew").value).toBe("Ship crew ");
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:06Z" }]);
    expect(nameOf("Ship crew").value).toBe("Ship crew");
  } finally {
    cleanup();
    update.mockRestore();
  }
});

test("a refusal shows as the server wrote it", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createDeliverySessionGroup").mockRejectedValue(
    new ApiError(409, {
      code: "SESSION_IN_GROUP",
      error: 'session s2 is already in the group "Release crew"; remove it there first',
    })
  );
  renderEditor();
  try {
    await user.click(screen.getByRole("checkbox", { name: "Planner two" }));
    await user.click(screen.getByLabelText("New group name"));
    await user.paste("Other");
    await user.click(screen.getByRole("button", { name: "Create group" }));
    expect(
      await screen.findByText(
        `Couldn't save the new group Other — session s2 is already in the group "Release crew"; remove it there first`
      )
    ).toBeDefined();
  } finally {
    cleanup();
    create.mockRestore();
  }
});

test("a refusal goes once the group it was about is renamed or removed", async () => {
  const user = userEvent.setup();
  const remove = spyOn(api, "deleteDeliverySessionGroup").mockRejectedValue(
    new ApiError(403, { code: "FORBIDDEN", error: "only its maker may delete a group" })
  );
  const other: DeliverySessionGroup = { ...crew, id: "2", name: "Night crew", sessions: ["s3"] };
  const editor = renderEditor([crew, other]);
  try {
    const refusal = (group: string) =>
      `Couldn't save the deletion of the group ${group} — only its maker may delete a group`;
    const deleteOf = async (group: string) =>
      user.click(
        within(screen.getByRole("group", { name: group })).getByRole("button", {
          name: "Delete group",
        })
      );

    await deleteOf("Release crew");
    expect(await screen.findByText(refusal("Release crew"))).toBeDefined();
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" }, other]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();

    await deleteOf("Night crew");
    expect(await screen.findByText(refusal("Night crew"))).toBeDefined();
    editor.draw([{ ...crew, name: "Ship crew", updated_at: "2026-10-12T00:00:00Z" }]);
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    cleanup();
    remove.mockRestore();
  }
});

test("a group made with its answer lost clears the form and says so, and a second press makes nothing", async () => {
  const user = userEvent.setup();
  const create = spyOn(api, "createDeliverySessionGroup").mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "made; the answer was lost" })
  );
  const { queryClient } = renderEditor();
  const reads = seedDeliveryReads(queryClient);
  try {
    await user.click(screen.getByRole("checkbox", { name: "Planner one" }));
    await user.click(screen.getByLabelText("New group name"));
    await user.paste("Crew");
    await user.click(screen.getByRole("button", { name: "Create group" }));
    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "The group “Crew” was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect((screen.getByLabelText("New group name") as HTMLInputElement).value).toBe("");
    expect(
      (screen.getByRole("checkbox", { name: "Planner one" }) as HTMLInputElement).checked
    ).toBe(false);
    expect(screen.getByRole("button", { name: "Create group" }).getAttribute("aria-disabled")).toBe(
      "true"
    );
    await waitFor(() => expect(queryClient.getQueryState(reads.run)?.isInvalidated).toBe(true));
    expect(create).toHaveBeenCalledTimes(1);
  } finally {
    cleanup();
    create.mockRestore();
  }
});
