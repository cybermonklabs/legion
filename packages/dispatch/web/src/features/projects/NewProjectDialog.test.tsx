import { afterEach, beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import type { AuthenticatedUser } from "@legion/contracts";
import { PROJECT_NAME_MAX } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { realClock } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, rows, textBoxes } from "../../__tests__/list-picks";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { projectDefaultAssigneesQuery, projectsQuery } from "../../api/queries";
import type { DispatchUser } from "../../api/read-shapes";
import { KeymapProvider } from "../../components/KeymapProvider";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { NewProjectDialog } from "./NewProjectDialog";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const made: Awaited<ReturnType<typeof api.createProject>> = {
  created_at: "2026-09-01T00:00:00Z",
  default_assignee: "alice",
  gated_steps: [],
  key: "QA",
  name: "Quality",
  open_asks: 0,
  proven_sessions: false,
};

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

function draw({
  readUsers = () => Promise.resolve([{ login: "alice" }, { login: "bob" }, { login: "carol" }]),
  whoAmI = () => Promise.resolve({ event_head: "0", kind: "user", login: "alice" }),
}: {
  readUsers?: () => Promise<DispatchUser[]>;
  whoAmI?: () => Promise<AuthenticatedUser>;
} = {}) {
  const createProject = spyOn(api, "createProject").mockResolvedValue(made);
  const listUsers = spyOn(api, "listUsers").mockImplementation(readUsers);
  const readMe = spyOn(api, "whoAmI").mockImplementation(whoAmI);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(queryClient, "invalidateQueries");
  const onClose = mock(() => undefined);
  const view = render(
    <QueryClientProvider client={queryClient}>
      <KeymapProvider>
        <NewProjectDialog onClose={onClose} restoreFocusTo={() => undefined} />
      </KeymapProvider>
    </QueryClientProvider>
  );
  restores.push(() => {
    view.unmount();
    queryClient.clear();
    for (const spy of [createProject, listUsers, readMe]) spy.mockRestore();
  });
  const reread = () => invalidate.mock.calls.map(([filters]) => filters?.queryKey);
  return { createProject, onClose, queryClient, reread };
}

const LISTS = expect.arrayContaining([
  projectsQuery().queryKey,
  projectDefaultAssigneesQuery().queryKey,
]);

const keyBox = () => screen.getByLabelText<HTMLInputElement>("Key");
const nameBox = () => screen.getByLabelText<HTMLInputElement>("Name");
const create = () => screen.getByRole("button", { name: "Create project" });

async function fill(user: UserEvent): Promise<void> {
  await waitFor(() => expect(screen.getByLabelText("Default assignee")).toHaveTextContent("alice"));
  await user.click(keyBox());
  await user.paste("qa ");
  await user.click(nameBox());
  await user.paste(" Quality ");
}

test("Create project sends the key in capitals, the name and the person who creates it, closes, and the lists are read again", async () => {
  const user = userEvent.setup();
  const { createProject, onClose, reread } = draw();
  expect(keyBox()).toHaveFocus();
  expect(keyBox()).toHaveAccessibleDescription("Each issue takes it: CORE-1, CORE-2.");
  expect(nameBox().maxLength).toBe(PROJECT_NAME_MAX);
  await fill(user);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(onClose).toHaveBeenCalledTimes(1));
  expect(createProject.mock.calls).toEqual([
    [{ default_assignee: "alice", key: "QA", name: "Quality" }, keyedAttempt],
  ]);
  expect(reread()).toEqual(LISTS);
});

test("a create answered KEY_COMMITTED empties the boxes, says the project was made, and stays open", async () => {
  const user = userEvent.setup();
  const { createProject, onClose, reread } = draw();
  createProject.mockRejectedValue(
    new ApiError(409, { code: "KEY_COMMITTED", error: "already made" })
  );
  await fill(user);
  await user.click(create());
  const note = await screen.findByTestId("landed-without-answer");
  expect(note).toHaveTextContent(
    "Project QA was made, but Dispatch lost its answer, so it may take a moment to appear."
  );
  expect([keyBox().value, nameBox().value]).toEqual(["", ""]);
  expect(screen.queryByRole("alert")).toBeNull();
  expect(onClose).not.toHaveBeenCalled();
  expect(reread()).toEqual(LISTS);
  await user.click(create());
  expect(createProject, "empty boxes send nothing").toHaveBeenCalledTimes(1);
  await user.click(keyBox());
  await user.paste("next");
  expect(screen.queryByTestId("landed-without-answer")).toBeNull();
});

test.each(["Key", "Name", "Create project"] as const)(
  "%s, held while the create is out, keeps the focus, and a second press sends nothing",
  async (label) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<never>();
    const { createProject } = draw();
    createProject.mockReturnValue(answer.promise);
    await fill(user);
    const control = label === "Create project" ? create() : screen.getByLabelText(label);
    await pressHeld(user, control, { name: label, sent: () => createProject.mock.calls.length });
    expect(create()).toHaveAttribute("aria-busy", "true");
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
  }
);

test("the Default assignee list holds a text box that narrows the people, and a pick is who the project names", async () => {
  const user = userEvent.setup();
  const people = Promise.withResolvers<DispatchUser[]>();
  const { createProject } = draw({ readUsers: () => people.promise });
  await fill(user);
  const trigger = screen.getByLabelText("Default assignee");
  const before = new Set(textBoxes());
  await user.click(trigger);
  const [search, ...others] = textBoxes().filter((box) => !before.has(box));
  if (search === undefined) throw new Error("the list holds no text box of its own");
  expect(others).toEqual([]);
  const list = listOf(search);
  await user.type(search, "car");
  expect(list).toHaveTextContent("Loading people…");
  await act(async () => people.resolve([{ login: "alice" }, { login: "bob" }, { login: "carol" }]));
  await waitFor(() => expect(rows(list)).toEqual(["carol"]));
  await user.keyboard("{Enter}");
  expect(trigger).toHaveFocus();
  expect(trigger).toHaveTextContent("carol");
  await user.click(create());
  await waitFor(() =>
    expect(createProject).toHaveBeenCalledWith(
      { default_assignee: "carol", key: "QA", name: "Quality" },
      keyedAttempt
    )
  );
});

test("with nobody to name as the default assignee, Create project sends nothing", async () => {
  const user = userEvent.setup();
  const { createProject } = draw({ whoAmI: () => new Promise(() => {}) });
  expect(screen.getByLabelText("Default assignee")).toBeDisabled();
  await user.click(keyBox());
  await user.paste("qa");
  await user.click(nameBox());
  await user.paste("Quality");
  await user.click(create());
  expect(createProject).not.toHaveBeenCalled();
});

test("a refused project stands in the dialog with its reason and what was typed", async () => {
  const user = userEvent.setup();
  const { createProject, onClose } = draw();
  createProject.mockRejectedValue(
    new ApiError(409, { code: "PROJECT_EXISTS", error: "the project QA exists" })
  );
  await fill(user);
  await user.click(create());
  expect(await within(screen.getByRole("dialog")).findByRole("alert")).toHaveTextContent(
    "the project QA exists"
  );
  expect([keyBox().value, nameBox().value.trim()]).toEqual(["QA", "Quality"]);
  expect(onClose).not.toHaveBeenCalled();
});

test.each(lateEndings)(
  "a new project %s says Retry makes it again, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    restores.push(realClock);
    const user = userOnFakeClock();
    const { createProject, queryClient } = draw();
    createProject.mockRejectedValue(
      new NetworkError("/api/v1/projects", new TypeError("Failed to fetch"))
    );
    await fill(user);
    await user.click(create());
    await end(queryClient, createProject);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the new project", "made", { method: "POST", stopped })
    );
  }
);
