import { expect, spyOn, test } from "bun:test";
import type { ProjectAccess } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName } from "../../__tests__/held-press";
import {
  expectKept,
  expectNothingActsAtOnce,
  expectReplaced,
  noAnswer,
} from "../../__tests__/kept-page";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { ProjectAccessPanel } from "./ProjectAccessPanel";

const publicAccess: ProjectAccess = {
  groups: [],
  not_signed_in: [],
  owner: "alice",
  people: ["guest@example.com"],
  project: "CORE",
  slack_channels: [],
  slack_channels_changed_at: null,
  visibility: "public",
};

test("Private project keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const getProjectAccess = spyOn(api, "getProjectAccess")
    .mockResolvedValueOnce(publicAccess)
    .mockReturnValueOnce(Promise.withResolvers<ProjectAccess>().promise)
    .mockRejectedValue(noAnswer());
  const answer = Promise.withResolvers<ProjectAccess>();
  let sends = 0;
  answerRequests(
    http.put("/api/v2/projects/CORE/access", async () => {
      sends += 1;
      return Response.json(await answer.promise);
    })
  );
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  try {
    render(
      <QueryClientProvider client={queryClient}>
        <ProjectAccessPanel project="CORE" />
      </QueryClientProvider>
    );
    const pressed = await screen.findByRole("switch", { name: "Private project" });
    await act(async () => {
      void queryClient.invalidateQueries({ exact: true, queryKey: ["project-access", "CORE"] });
    });
    expect(getProjectAccess).toHaveBeenCalledTimes(2);

    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(sends).toBe(1));
    await act(async () => answer.resolve({ ...publicAccess, visibility: "private" }));
    await screen.findByText("Could not refresh the project access. Showing what was last loaded.");
    await afterFrameAndTasks();
    expectKept("the project access", pressed, "Private project");
    expect(pressed).not.toBeChecked();
  } finally {
    cleanup();
    queryClient.clear();
    stopFocusFixup();
    getProjectAccess.mockRestore();
  }
});

test("the project's access keeps its controls, a typed address and the focus when the read of the reader's rights gets no answer, and gives way when Dispatch refuses it", async () => {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const getProjectAccess = spyOn(api, "getProjectAccess").mockResolvedValue(publicAccess);
  const queryClient = appQueryClient();
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "guest@example.com" }]);
  render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ProjectAccessPanel project="CORE" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await screen.findByRole("switch", { name: "Private project" });
  const box = await searchPeople(user, "Add people");
  await user.keyboard("bob@example.com");
  const getMe = spyOn(api, "getMe").mockRejectedValue(noAnswer());
  try {
    getProjectAccess.mockRejectedValue(noAnswer());
    await act(() => queryClient.invalidateQueries());
    await afterFrameAndTasks();
    expectKept("the project access", box, "Search people");
    expect(box).toHaveValue("bob@example.com");
    expect(screen.getByRole("switch", { name: "Private project" })).not.toHaveAttribute(
      "aria-disabled"
    );
    screen.getByRole("button", { name: "Remove guest@example.com" });

    getMe.mockRejectedValue(new ApiError(403, { error: "not yours" }));
    await act(() => queryClient.invalidateQueries({ exact: true, queryKey: ["me"] }));
    await afterFrameAndTasks();
    expect(screen.queryByRole("switch", { name: "Private project" })).toBeNull();
    expect(screen.queryByText("guest@example.com")).toBeNull();
    screen.getByText("Could not check project access permissions.");
  } finally {
    cleanup();
    queryClient.clear();
    stopFocusFixup();
    getProjectAccess.mockRestore();
    getMe.mockRestore();
    listUsers.mockRestore();
  }
});

const enterOn = async (user: UserEvent, control: HTMLElement) => {
  act(() => control.focus());
  await user.keyboard("{Enter}");
};

async function searchPeople(user: UserEvent, trigger: string): Promise<HTMLElement> {
  await enterOn(user, screen.getByRole("button", { name: trigger }));
  const search = await screen.findByRole("combobox", { name: "Search people" });
  act(() => search.focus());
  return search;
}

async function confirmTransfer(user: UserEvent): Promise<void> {
  const dialog = await screen.findByRole("dialog", { name: "Transfer ownership?" });
  await afterFrameAndTasks();
  await enterOn(user, within(dialog).getByRole("button", { name: "Transfer ownership" }));
}

const ACCESS_PRESSES = {
  "Private project": (user: UserEvent) =>
    enterOn(user, screen.getByRole("switch", { name: "Private project" })),
  "Enter on a typed address in Add people": async (user: UserEvent) => {
    await searchPeople(user, "Add people");
    await user.keyboard("bob@example.com{Enter}");
  },
  "a person picked in Add people": async (user: UserEvent) => {
    await searchPeople(user, "Add people");
    await user.click(await screen.findByRole("option", { name: "bob@example.com" }));
  },
  "Remove guest@example.com": (user: UserEvent) =>
    enterOn(user, screen.getByRole("button", { name: "Remove guest@example.com" })),
  "Enter on a person in Choose new owner, confirmed,": async (user: UserEvent) => {
    const search = await searchPeople(user, "Choose new owner");
    await screen.findByRole("option", { name: "bob@example.com" });
    await enterOn(user, search);
    await confirmTransfer(user);
  },
  "a person picked in Choose new owner, confirmed,": async (user: UserEvent) => {
    await searchPeople(user, "Choose new owner");
    await user.click(await screen.findByRole("option", { name: "bob@example.com" }));
    await confirmTransfer(user);
  },
} as const;

const ACCESS_AFTER: Partial<Record<keyof typeof ACCESS_PRESSES, Partial<ProjectAccess>>> = {
  "Remove guest@example.com": { people: [] },
  "Enter on a person in Choose new owner, confirmed,": { owner: "bob@example.com" },
  "a person picked in Choose new owner, confirmed,": { owner: "bob@example.com" },
};

async function pressBeforeRefusal(
  name: keyof typeof ACCESS_PRESSES,
  answer: "landing over a read already out" | "saved before",
  refused: ApiError,
  expectLanding: () => void
) {
  const user = userEvent.setup();
  const stopFocusFixup = emulateChromiumFocusFixup();
  const queryClient = appQueryClient();
  const readBefore = Promise.withResolvers<ProjectAccess>();
  const read = Promise.withResolvers<ProjectAccess>();
  const getProjectAccess = spyOn(api, "getProjectAccess").mockResolvedValueOnce(publicAccess);
  const written = Promise.withResolvers<Response>();
  let sends = 0;
  const write = async () => {
    sends += 1;
    return written.promise;
  };
  answerRequests(
    http.put("/api/v2/projects/CORE/access", write),
    http.put("/api/v2/projects/CORE/access/persons/:email", write),
    http.delete("/api/v2/projects/CORE/access/persons/:email", write)
  );
  const listUsers = spyOn(api, "listUsers").mockResolvedValue([{ login: "bob@example.com" }]);
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={queryClient}>
          <main>
            <ProjectAccessPanel project="CORE" />
          </main>
        </QueryClientProvider>
      </MemoryRouter>
    );
    await screen.findByRole("switch", { name: "Private project" });
    if (answer === "landing over a read already out") {
      getProjectAccess.mockReturnValueOnce(readBefore.promise);
      await act(async () => {
        void queryClient.invalidateQueries({ exact: true, queryKey: ["project-access", "CORE"] });
      });
    }
    const before = getProjectAccess.mock.calls.length;
    getProjectAccess.mockReturnValue(read.promise);
    await ACCESS_PRESSES[name](user);
    await waitFor(() => expect(sends).toBe(1));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    await act(async () => {
      written.resolve(
        answer === "saved before"
          ? Response.json({ code: "KEY_COMMITTED", error: "already made" }, { status: 409 })
          : Response.json({ ...publicAccess, ...ACCESS_AFTER[name] })
      );
    });
    await afterFrameAndTasks();
    await act(async () => readBefore.resolve(publicAccess));
    await waitFor(() => expect(getProjectAccess.mock.calls.length).toBeGreaterThan(before));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    expect(document.activeElement).not.toBe(document.body);
    await act(async () => read.reject(refused));
    await waitFor(() => expect(screen.queryByText("People on the access list")).toBeNull());
    await waitFor(() =>
      expect(queryClient.isFetching({ queryKey: ["project-access", "CORE"] })).toBe(0)
    );
    await afterFrameAndTasks();
    expectLanding();
    if (document.activeElement?.textContent !== "Retry") return;
    getProjectAccess.mockResolvedValue(publicAccess);
    await act(async () => void queryClient.invalidateQueries());
    await screen.findByRole("switch", { name: "Private project" });
    await afterFrameAndTasks();
    expectNothingActsAtOnce();
    await user.keyboard(" ");
    expect(sends).toBe(1);
  } finally {
    cleanup();
    queryClient.clear();
    stopFocusFixup();
    getProjectAccess.mockRestore();
    listUsers.mockRestore();
  }
}

const accessPresses = Object.keys(ACCESS_PRESSES) as (keyof typeof ACCESS_PRESSES)[];

test.each(
  accessPresses.flatMap(
    (name) =>
      [
        [name, 403, "saved before"],
        [name, 404, "landing over a read already out"],
      ] as const
  )
)(
  "%s hands the focus to the error's place when Dispatch answers the read after it with %i, its write %s, and to nothing that acts at once when the page answers",
  (name, status, answer) =>
    pressBeforeRefusal(name, answer, new ApiError(status, { error: "not yours" }), () =>
      expectReplaced("not yours")
    )
);

test("Private project hands the focus to Back to inbox when Dispatch answers the read after it that there is no such project", () =>
  pressBeforeRefusal(
    "Private project",
    "saved before",
    new ApiError(404, { code: "PROJECT_NOT_FOUND", error: "no such project" }),
    () =>
      expect(
        focusedName(screen.getByRole("link", { name: "Back to inbox" }), "Back to inbox")
      ).toBe("Back to inbox")
  ));
