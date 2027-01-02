import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { heldNotDisabled, pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { boxTakes, serverTakes } from "../../__tests__/repository-rows";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { coreRepository, drawSettings, repositoryServer } from "./project-settings-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

const core = coreRepository;
const infra = { ...coreRepository, repo: "acme/infra" };

function draw(
  server: ReturnType<typeof repositoryServer>,
  repositories: typeof api.listProjectArchitectureSources = server.list
) {
  const writes = {
    put: spyOn(api, "putArchitectureSource").mockImplementation(server.put),
    remove: spyOn(api, "deleteArchitectureSource").mockImplementation(server.remove),
    sync: spyOn(api, "syncArchitectureSource").mockImplementation(server.syncs()),
  };
  const page = drawSettings({ repositories });
  restores.push(() => {
    page.restore();
    for (const write of Object.values(writes)) write.mockRestore();
  });
  return { ...page, ...writes };
}

const region = () => within(screen.getByRole("region", { name: "Architecture repositories" }));
const row = (repo: string) => screen.findByRole("row", { name: repo });
const actOf = (act: "Refresh" | "Remove", repo: string) =>
  screen.findByRole<HTMLButtonElement>("button", { name: `${act} ${repo}` });
const factsOf = async (repo: string) =>
  within(await row(repo))
    .getAllByRole("cell")
    .slice(0, 4)
    .map((cell) => cell.textContent);
const dropped = () => Promise.reject(new NetworkError("/api", new TypeError("Failed to fetch")));

async function openDialog(user: UserEvent) {
  await user.click(await screen.findByRole("button", { name: "Add a repository" }));
  return within(await screen.findByRole("dialog", { name: "Add a repository" }));
}

test("a repository is added in the dialog, and its row appears", async () => {
  const user = userEvent.setup();
  const { put } = draw(repositoryServer([]));
  expect(await region().findByText("No repositories.")).toBeVisible();
  const dialog = await openDialog(user);
  const field = dialog.getByRole("textbox", { name: "Repository" });
  await waitFor(() => expect(field).toHaveFocus());
  await user.paste("acme/infra");
  expect(dialog.getByRole("textbox", { name: "Branch" })).toHaveValue("main");
  await user.click(dialog.getByRole("button", { name: "Add" }));
  expect(put).toHaveBeenCalledWith("CORE", "acme/infra", { branch: "main" }, keyedAttempt);
  expect(await factsOf("acme/infra")).toEqual(["acme/infra", "main", "0", "Not yet"]);
  expect(screen.queryByRole("dialog")).toBeNull();
  expect(screen.getByRole("button", { name: "Add a repository" })).toHaveFocus();
});

test("a repository that Dispatch cannot read keeps the dialog open with the reason", async () => {
  const user = userEvent.setup();
  const reason = "the GitHub App is not installed on acme/infra";
  const { put } = draw(repositoryServer([]));
  put.mockRejectedValue(new ApiError(409, { code: "SOURCE_ACCESS", error: reason }));
  const dialog = await openDialog(user);
  await user.type(dialog.getByRole("textbox", { name: "Repository" }), "acme/infra");
  await user.click(dialog.getByRole("button", { name: "Add" }));
  expect(await dialog.findByRole("alert")).toHaveTextContent(reason);
  expect(dialog.getByRole("textbox", { name: "Repository" })).toHaveValue("acme/infra");
});

test("without a repository the dialog asks for one and sends nothing", async () => {
  const user = userEvent.setup();
  const { put } = draw(repositoryServer([]));
  const dialog = await openDialog(user);
  const asked = jest.fn();
  dialog.getByRole("textbox", { name: "Repository" }).addEventListener("invalid", asked);
  await user.click(dialog.getByRole("button", { name: "Add" }));
  expect(asked).toHaveBeenCalledTimes(1);
  expect(put).not.toHaveBeenCalled();
});

test("the dialog's box takes exactly the repository names that Dispatch takes", async () => {
  const user = userEvent.setup();
  draw(repositoryServer([]));
  const dialog = await openDialog(user);
  const box = dialog.getByRole<HTMLInputElement>("textbox", { name: "Repository" });
  expect(await boxTakes(user, box)).toEqual(serverTakes);
});

test("each repository is a row with its facts, and is refreshed and removed on its own", async () => {
  const user = userEvent.setup();
  const reason = 'component id "web" is already a component of CORE from acme/core';
  const { remove, sync } = draw(
    repositoryServer([
      {
        ...core,
        components: 36,
        last_commit: "3be61df5aa001122334455667788990011223344",
        last_sync_at: "2026-09-10T00:00:00Z",
      },
      {
        ...infra,
        components: 1,
        last_commit: "9f1e2d3c4b5a69788796a5b4c3d2e1f0a9b8c7d6",
        last_error: reason,
        last_sync_at: "2026-09-10T00:00:00Z",
      },
    ])
  );
  expect((await factsOf("acme/core")).slice(0, 3)).toEqual(["acme/core", "main", "36"]);
  expect(await factsOf("acme/infra")).toEqual(["acme/infra", "main", "1", "Failed"]);
  expect(
    region().getByText(`acme/infra: ${reason}. The model of 9f1e2d3c4b5a stays up.`)
  ).toBeVisible();

  await user.click(await actOf("Refresh", "acme/infra"));
  expect(sync).toHaveBeenCalledWith("CORE", "acme/infra", keyedAttempt);
  await waitFor(async () =>
    expect(await actOf("Remove", "acme/core")).not.toHaveAttribute("aria-disabled")
  );
  await user.click(await actOf("Remove", "acme/core"));
  await waitFor(() => expect(screen.queryByRole("row", { name: "acme/core" })).toBeNull());
  expect(remove).toHaveBeenCalledWith("CORE", "acme/core", keyedAttempt);
  expect(sync).toHaveBeenCalledTimes(1);
  expect(remove).toHaveBeenCalledTimes(1);
  expect(await row("acme/infra")).toBeVisible();
});

test("several repositories that could not be read are counted, and the first is named", async () => {
  draw(
    repositoryServer([
      { ...core, last_error: "no file architecture.yaml" },
      { ...infra, last_error: "no access" },
    ])
  );
  expect(
    await region().findByText("2 repositories failed. acme/core: no file architecture.yaml.")
  ).toBeVisible();
});

test.each(["Refresh", "Remove"] as const)(
  "%s, held while its write is out, keeps the focus, and a second press sends nothing",
  async (name) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<never>();
    const { remove, sync } = draw(repositoryServer([core]));
    remove.mockReturnValue(answer.promise);
    sync.mockReturnValue(answer.promise);
    const pressed = await actOf(name, "acme/core");
    await pressHeld(user, pressed, {
      name: `${name} acme/core`,
      sent: () => remove.mock.calls.length + sync.mock.calls.length,
    });
    expect(pressed).toHaveAttribute("aria-busy", "true");
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
  }
);

test.each([
  ["Add", "button"],
  ["Repository", "textbox"],
  ["Branch", "textbox"],
] as const)(
  "%s in the dialog, held while the repository is being added, keeps the focus and sends nothing more",
  async (name, role) => {
    const user = userEvent.setup();
    const answer = Promise.withResolvers<never>();
    const { put } = draw(repositoryServer([]));
    put.mockReturnValue(answer.promise);
    const dialog = await openDialog(user);
    await user.type(dialog.getByRole("textbox", { name: "Repository" }), "acme/infra");
    await pressHeld(user, dialog.getByRole(role, { name }), {
      name,
      sent: () => put.mock.calls.length,
    });
    expect(dialog.getByRole("button", { name: "Add" })).toHaveAttribute("aria-busy", "true");
    await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
  }
);

test("while one repository refreshes, Refresh of every other one is held and says why", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  const { sync } = draw(repositoryServer([core, infra]));
  sync.mockReturnValue(answer.promise);
  const pressed = await actOf("Refresh", "acme/infra");
  await user.click(pressed);
  await waitFor(() => expect(sync).toHaveBeenCalledTimes(1));
  expect(pressed).toHaveAttribute("aria-busy", "true");
  expect(pressed).toHaveTextContent("Refreshing…");
  expect(pressed).not.toHaveAccessibleDescription();
  const other = await actOf("Refresh", "acme/core");
  expect(heldNotDisabled(other, "Refresh acme/core")).toBe(true);
  expect(other).not.toHaveAttribute("aria-busy");
  expect(other).toHaveAccessibleDescription("Another repository is refreshing.");
  await user.click(other);
  expect(sync).toHaveBeenCalledTimes(1);
  await act(async () => answer.reject(new ApiError(409, { error: "Refresh refused" })));
  await waitFor(() => expect(other).not.toHaveAttribute("aria-disabled"));
  expect(other).not.toHaveAccessibleDescription();
});

test("Remove hands the focus to the row above once its repository has left the list", async () => {
  const user = userEvent.setup();
  const server = repositoryServer([core, infra]);
  const reread = Promise.withResolvers<void>();
  const { client, reads } = draw(server);
  const pressed = await actOf("Remove", "acme/infra");
  reads.repositories.mockImplementation(async () => {
    await reread.promise;
    return server.list();
  });
  const stopFixup = emulateChromiumFocusFixup();
  try {
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(client.isFetching()).toBe(1));
    await afterFrameAndTasks();
    expect(pressed).toHaveFocus();
    await act(async () => reread.resolve());
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(await actOf("Remove", "acme/core")).toHaveFocus();
  } finally {
    stopFixup();
  }
});

test("a removal of a repository that is gone already is done, not refused", async () => {
  const server = repositoryServer([core]);
  const { remove } = draw(server);
  remove.mockImplementation(async (project, repo) => {
    await server.remove(project, repo);
    throw new ApiError(404, { code: "SOURCE_NOT_FOUND", error: "no architecture source" });
  });
  await userEvent.setup().click(await actOf("Remove", "acme/core"));
  expect(await region().findByText("No repositories.")).toBeVisible();
  expect(region().queryByRole("alert")).toBeNull();
});

test("a refused removal or refresh names its repository, and goes once that repository leaves", async () => {
  const user = userEvent.setup();
  const server = repositoryServer([core, infra]);
  const { client, remove, sync } = draw(server);
  const refuse = (error: string) => new ApiError(403, { code: "FORBIDDEN", error });
  sync.mockRejectedValue(refuse("not yours to refresh"));
  remove.mockRejectedValue(refuse("not yours to remove"));
  await user.click(await actOf("Refresh", "acme/infra"));
  const refreshRefusal = "Couldn't refresh acme/infra — not yours to refresh";
  expect(await region().findByText(refreshRefusal)).toBeVisible();
  await user.click(await actOf("Remove", "acme/core"));
  const removeRefusal = "Couldn't remove acme/core.";
  expect(await region().findByText(removeRefusal)).toBeVisible();

  await server.remove("CORE", "acme/infra");
  await act(() => client.invalidateQueries());
  await waitFor(() => expect(region().queryByText(refreshRefusal)).toBeNull());
  expect(region().getByText(removeRefusal)).toBeVisible();

  await server.remove("CORE", "acme/core");
  await act(() => client.invalidateQueries());
  expect(await region().findByText("No repositories.")).toBeVisible();
  expect(region().queryByRole("alert")).toBeNull();
});

test("a refresh that could not read the repository shows Failed in its row and the reason above the table", async () => {
  const server = repositoryServer([core]);
  const { sync } = draw(server);
  sync.mockImplementation(server.syncs({ last_error: "the GitHub App cannot read acme/core" }));
  expect((await factsOf("acme/core"))[3]).toBe("Not yet");
  await userEvent.setup().click(await actOf("Refresh", "acme/core"));
  expect(
    await region().findByText("acme/core: the GitHub App cannot read acme/core.")
  ).toBeVisible();
  expect((await factsOf("acme/core"))[3]).toBe("Failed");
});

test("Retry of a failed first read says that the repositories load, not that there are none", async () => {
  const user = userEvent.setup();
  const retried = Promise.withResolvers<void>();
  let failing = true;
  const server = repositoryServer([]);
  draw(server, async () => {
    if (failing) throw new ApiError(500, { code: "INTERNAL", error: "boom" });
    await retried.promise;
    return server.list();
  });
  expect(await region().findByRole("alert")).toHaveTextContent("Could not load repositories.");
  failing = false;
  await user.click(region().getByRole("button", { name: "Retry loading repositories" }));
  expect(region().queryByText("No repositories.")).toBeNull();
  await act(async () => retried.resolve());
  expect(await region().findByText("No repositories.")).toBeVisible();
  expect(region().queryByRole("alert")).toBeNull();
});

test("Retry of a stopped save goes under its key, and a save of another branch under its own", async () => {
  const { client, put } = draw(repositoryServer([]));
  const saves: { branch: string; key: string }[] = [];
  put.mockImplementation((project, repo, { branch }, bounds) => {
    const path = `/api/v2/projects/${project}/architecture-sources/${repo}`;
    bounds.sent?.({ body: { branch }, method: "PUT", path });
    saves.push({ branch, key: bounds.key });
    return dropped();
  });
  const dialog = await openDialog(userEvent.setup());
  const keysOf = (from: number) => [...new Set(saves.slice(from).map(({ key }) => key))];
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    await user.click(dialog.getByRole("textbox", { name: "Repository" }));
    await user.paste("acme/infra");
    await user.click(dialog.getByRole("button", { name: "Add" }));
    await stopTheLateWrite(client);
    const first = saves[0]?.key ?? "";
    expect(dialog.getByRole("alert").querySelector("p")?.textContent).toBe(
      "Dispatch has not confirmed the repository: it may have been saved. Retry sends it again. " +
        "If you retry within 24 hours of the first try, Dispatch makes this change only once. " +
        "After 24 hours, a Retry is a new write, so check first that nobody has made a newer change."
    );
    const retried = saves.length;
    await user.click(dialog.getByRole("button", { name: "Retry" }));
    await stopTheLateWrite(client);
    expect(keysOf(retried)).toEqual([first]);

    const changed = saves.length;
    await user.clear(dialog.getByRole("textbox", { name: "Branch" }));
    await user.type(dialog.getByRole("textbox", { name: "Branch" }), "next");
    await user.click(dialog.getByRole("button", { name: "Add" }));
    await stopTheLateWrite(client);
    expect(new Set(saves.slice(changed).map(({ branch }) => branch))).toEqual(new Set(["next"]));
    expect(keysOf(changed)).toHaveLength(1);
    expect(keysOf(changed)).not.toEqual([first]);
  } finally {
    realClock();
  }
});

test.each([
  ["Remove", "DELETE", "the removal of acme/core"],
  ["Refresh", "POST", "the refresh of acme/core"],
] as const)(
  "a %s that the reader stopped is said to be not confirmed",
  async (name, method, what) => {
    const { client, remove, sync } = draw(repositoryServer([core]));
    remove.mockImplementation(dropped);
    sync.mockImplementation(dropped);
    const pressed = await actOf(name, "acme/core");
    jest.useFakeTimers();
    try {
      await userOnFakeClock().click(pressed);
      await stopTheLateWrite(client);
      expect(region().getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote(what, "made", { method, stopped: new SendStoppedError() })
      );
    } finally {
      realClock();
    }
  }
);
