import { afterEach, beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { ProjectV2 } from "@legion/contracts/dispatch-api-v2";
import { QueryClient } from "@tanstack/react-query";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { heldNotDisabled } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { openList, panelOf, pick, pickNamed, rows } from "../../__tests__/list-picks";
import { rowsAsTyped } from "../../__tests__/repository-rows";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { legionDaemonQuery, projectDefaultAssigneesQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import type { ProjectDefaultAssignee } from "../../api/read-shapes";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import {
  assigneeServer,
  core,
  coreDaemon,
  coreRepository,
  daemonServer,
  drawSettings,
  inSetting,
  patched,
  projectServer,
  setting,
} from "./project-settings-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0).reverse()) restore();
});

function draw(...options: Parameters<typeof drawSettings>) {
  const page = drawSettings(...options);
  restores.push(page.restore);
  return page;
}

function replaced<Spy extends { mockRestore(): void }>(spy: Spy): Spy {
  restores.push(() => spy.mockRestore());
  return spy;
}

const ASSIGNEE = "Default assignee";
const REPOSITORY = "Default repository";
const DAEMON = "Legion daemon";
const unanswered = (path: string) => new NetworkError(path, new TypeError("Failed to fetch"));

const edit = (label: string) => screen.findByRole("button", { name: `Edit ${label}` });

async function save(user: UserEvent, label: string, typed: string): Promise<void> {
  await user.click(await edit(label));
  const field = screen.getByRole("textbox", { name: label });
  await user.clear(field);
  if (typed !== "") await user.paste(typed);
  await user.click(screen.getByRole("button", { name: "Save" }));
}

test("the list of the default assignee narrows to what is typed, and a pick saves it", async () => {
  const user = userEvent.setup();
  const patch = replaced(spyOn(api, "patchProject")).mockImplementation(async (_project, input) =>
    patched(core, input)
  );
  const { reads } = draw();
  const trigger = await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await waitFor(() => expect(trigger).toHaveTextContent("alice"));
  const list = await openList(user, ASSIGNEE);
  await within(list).findByRole("option", { name: "carol" });
  await user.type(within(panelOf(trigger)).getByRole("combobox"), "bo");
  expect(rows(list)).toEqual(["bob"]);
  reads.assignees.mockResolvedValue([{ assignee: "bob", project: "CORE" }]);
  await user.keyboard("{Enter}");
  expect(trigger).toHaveFocus();
  await waitFor(() => expect(trigger).toHaveTextContent("bob"));
  await waitFor(() =>
    expect(patch).toHaveBeenCalledWith("CORE", { default_assignee: "bob" }, keyedAttempt)
  );
  expect(patch).toHaveBeenCalledTimes(1);
});

test("a list of people that cannot be read says so, and a pick of the same person saves nothing", async () => {
  const user = userEvent.setup();
  const patch = replaced(spyOn(api, "patchProject"));
  draw({ users: () => Promise.reject(new Error("people unreachable")) });
  const trigger = await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await waitFor(() => expect(trigger).toHaveTextContent("alice"));
  await user.click(trigger);
  const panel = panelOf(trigger);
  expect(await within(panel).findByText("Could not load the people list.")).toBeVisible();
  await user.click(within(panel).getByRole("option", { name: "alice" }));
  expect(trigger).toHaveFocus();
  await act(async () => {});
  expect(patch).not.toHaveBeenCalled();
});

test("a read of the default assignees asked while a pick saved does not put back the person it replaced", async () => {
  const user = userEvent.setup();
  const alice: ProjectDefaultAssignee[] = [{ assignee: "alice", project: "CORE" }];
  const bob: ProjectDefaultAssignee[] = [{ assignee: "bob", project: "CORE" }];
  const staleRead = Promise.withResolvers<ProjectDefaultAssignee[]>();
  const saved = Promise.withResolvers<ProjectV2>();
  replaced(spyOn(api, "patchProject")).mockReturnValue(saved.promise);
  const { client, reads } = draw({
    client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
  });
  const trigger = await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await waitFor(() => expect(trigger).toHaveTextContent("alice"));
  reads.assignees.mockResolvedValue(bob).mockReturnValueOnce(staleRead.promise);
  await pick(user, ASSIGNEE, "bob");
  const { queryKey } = projectDefaultAssigneesQuery();
  await act(async () => void client.invalidateQueries({ queryKey }));
  await act(async () => saved.resolve(patched(core, { default_assignee: "bob" })));
  await waitFor(() => expect(client.isMutating()).toBe(0));
  expect(trigger).toHaveTextContent("bob");
  await act(async () => {
    staleRead.resolve(alice);
    await settle();
  });
  expect(trigger).toHaveTextContent("bob");
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(client.getQueryData<ProjectDefaultAssignee[]>(queryKey)).toEqual(bob);
});

test("Retry after two stopped saves of the default assignee makes the newer one again", async () => {
  const patch = replaced(spyOn(api, "patchProject")).mockRejectedValue(
    unanswered("/api/v2/projects/CORE")
  );
  const { client } = draw({ assignees: async () => [{ assignee: "bob", project: "CORE" }] });
  await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    await pick(user, ASSIGNEE, "alice");
    await stopTheLateWrite(client);
    const first = patch.mock.calls[0]?.[2]?.key;
    await pick(user, ASSIGNEE, "alice");
    await tick(0);
    const second = patch.mock.calls.at(-1)?.[2]?.key;
    expect(second).not.toBe(first);
    await stopTheLateWrite(client);
    const sent = patch.mock.calls.length;
    patch.mockResolvedValueOnce(patched(core, { default_assignee: "alice" }));
    await user.click(inSetting(ASSIGNEE).getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(patch).toHaveBeenCalledTimes(sent + 1);
    expect(patch.mock.calls.at(-1)?.[2]?.key).toBe(second);
  } finally {
    realClock();
  }
});

test("default assignees picked while one is saving show, and only the newest follows the held save", async () => {
  const user = userEvent.setup();
  const server = assigneeServer([{ assignee: "alice", project: "CORE" }]);
  const patch = replaced(spyOn(api, "patchProject")).mockImplementation(server.patch);
  const { reads } = draw({ assignees: server.list });
  const trigger = await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await waitFor(() => expect(trigger).toHaveTextContent("alice"));
  expect(reads.users).not.toHaveBeenCalled();
  const release = server.hold();
  await pick(user, ASSIGNEE, "bob");
  await waitFor(() => expect(server.sent).toEqual(["bob"]));
  for (const login of ["alice", "carol"]) {
    await pick(user, ASSIGNEE, login);
    await waitFor(() => expect(trigger).toHaveTextContent(login));
  }
  await act(async () => {});
  expect(patch).toHaveBeenCalledTimes(1);
  await act(async () => release());
  await waitFor(() => expect(server.rows()).toEqual([{ assignee: "carol", project: "CORE" }]));
  expect(server.sent).toEqual(["bob", "carol"]);
  expect(trigger).toHaveTextContent("carol");
});

test("a default assignee picked after the tab was left supersedes the pick that waited, and follows the held save", async () => {
  const user = userEvent.setup();
  const server = assigneeServer([{ assignee: "alice", project: "CORE" }]);
  replaced(spyOn(api, "patchProject")).mockImplementation(server.patch);
  const page = draw({ assignees: server.list });
  await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  const release = server.hold();
  await pick(user, ASSIGNEE, "bob");
  await waitFor(() => expect(server.sent).toEqual(["bob"]));
  await pick(user, ASSIGNEE, "carol");
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("carol"));
  page.leave();
  page.open();
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("carol"));
  await pick(user, ASSIGNEE, "alice");
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("alice"));
  await act(async () => {});
  expect(server.sent).toEqual(["bob"]);
  await act(async () => release());
  await waitFor(() => expect(server.sent).toEqual(["bob", "alice"]));
  await waitFor(() => expect(server.rows()).toEqual([{ assignee: "alice", project: "CORE" }]));
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("alice"));
});

test("a default assignee that Dispatch refuses goes back, with the reason and a Retry on the tab of its own project, also after the tab was left", async () => {
  const user = userEvent.setup();
  const server = assigneeServer([
    { assignee: "alice", project: "CORE" },
    { assignee: "alice", project: "OPS" },
  ]);
  const refusal = Promise.withResolvers<ProjectV2>();
  const patch = replaced(spyOn(api, "patchProject"))
    .mockReturnValueOnce(refusal.promise)
    .mockImplementation(server.patch);
  const page = draw({
    assignees: server.list,
    projects: async () => [core, { ...core, key: "OPS", name: "Ops" }],
  });
  await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await pick(user, ASSIGNEE, "bob");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  page.leave();
  const reason = "bob has never signed in";
  await act(async () =>
    refusal.reject(new ApiError(400, { code: "ASSIGNEE_NOT_ALLOWED", error: reason }))
  );

  page.open("OPS");
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("alice"));
  expect(inSetting(ASSIGNEE).queryByRole("alert")).toBeNull();
  await pick(user, ASSIGNEE, "carol");
  await waitFor(() => expect(server.rows()).toContainEqual({ assignee: "carol", project: "OPS" }));
  page.leave();

  page.open();
  expect(await inSetting(ASSIGNEE).findByRole("alert")).toHaveTextContent(reason);
  expect(screen.getByRole("button", { name: pickNamed(ASSIGNEE) })).toHaveTextContent("alice");
  await user.click(inSetting(ASSIGNEE).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(server.rows()).toContainEqual({ assignee: "bob", project: "CORE" }));
  await waitFor(() => expect(inSetting(ASSIGNEE).queryByRole("alert")).toBeNull());
  expect(setting(ASSIGNEE)).toHaveTextContent("bob");
  expect(patch.mock.calls).toEqual([
    ["CORE", { default_assignee: "bob" }, keyedAttempt],
    ["OPS", { default_assignee: "carol" }, keyedAttempt],
    ["CORE", { default_assignee: "bob" }, keyedAttempt],
  ]);
});

test("a setting that is being read says so and offers no control", async () => {
  draw({ assignees: () => new Promise(() => {}), daemon: () => new Promise(() => {}) });
  for (const label of [ASSIGNEE, DAEMON]) {
    expect(setting(label)).toHaveTextContent("Loading…");
    expect(inSetting(label).queryByRole("button")).toBeNull();
  }
  await act(settle);
});

test("the default repository reads None for a project without one", async () => {
  draw();
  await edit(REPOSITORY);
  expect(setting(REPOSITORY)).toHaveTextContent("None");
});

test("Save sends the typed repository, shows what Dispatch stored and gives the focus back to Edit", async () => {
  const user = userEvent.setup();
  const server = projectServer(core);
  const patch = replaced(spyOn(api, "patchProject")).mockImplementation(server.patch);
  draw({ projects: server.list });
  await save(user, REPOSITORY, "Acme/Gadgets");
  expect(patch).toHaveBeenCalledWith("CORE", { default_repository: "Acme/Gadgets" }, keyedAttempt);
  await waitFor(() => expect(setting(REPOSITORY)).toHaveTextContent("acme/gadgets"));
  expect(await edit(REPOSITORY)).toHaveFocus();
  expect(patch).toHaveBeenCalledTimes(1);
});

test("an empty default repository is taken away", async () => {
  const user = userEvent.setup();
  const server = projectServer({ ...core, default_repo: "acme/widgets" });
  const patch = replaced(spyOn(api, "patchProject")).mockImplementation(server.patch);
  draw({ projects: server.list });
  await waitFor(() => expect(setting(REPOSITORY)).toHaveTextContent("acme/widgets"));
  await save(user, REPOSITORY, "");
  expect(patch).toHaveBeenCalledWith("CORE", { default_repository: null }, keyedAttempt);
  await waitFor(() => expect(setting(REPOSITORY)).toHaveTextContent("None"));
});

test("a repository that is not owner/name is refused under the field, and nothing is sent", async () => {
  const user = userEvent.setup();
  const patch = replaced(spyOn(api, "patchProject"));
  draw();
  await user.click(await edit(REPOSITORY));
  const field = screen.getByRole("textbox", { name: REPOSITORY });
  expect(field).toHaveFocus();
  for (const typed of ["acme gadgets", "acme", "acme/gadgets/extra"]) {
    await user.clear(field);
    await user.paste(typed);
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(inSetting(REPOSITORY).getByRole("alert")).toHaveTextContent(
      "Write the repository as owner/name."
    );
    expect(field).toHaveValue(typed);
    expect(field).toHaveAttribute("aria-invalid", "true");
    expect(field).toHaveAccessibleDescription("Write the repository as owner/name.");
    await user.click(field);
  }
  await user.type(field, "x");
  expect(screen.queryByRole("alert")).toBeNull();
  expect(field).not.toHaveAttribute("aria-invalid", "true");
  expect(patch).not.toHaveBeenCalled();
});

test("the default repository's field sends each name that Dispatch takes, and refuses each that it refuses", async () => {
  const user = userEvent.setup();
  const patch = replaced(spyOn(api, "patchProject")).mockImplementation(async (_project, input) =>
    patched(core, input)
  );
  const { client } = draw();
  const answered: { refusal: string | null; sent: unknown[]; value: string }[] = [];
  for (const { value } of rowsAsTyped) {
    patch.mockClear();
    await save(user, REPOSITORY, value);
    await waitFor(() => expect(client.isMutating()).toBe(0));
    answered.push({
      refusal: inSetting(REPOSITORY).queryByRole("alert")?.textContent ?? null,
      sent: patch.mock.calls.map(([, input]) => input),
      value,
    });
    const cancel = screen.queryByRole("button", { name: "Cancel" });
    if (cancel !== null) await user.click(cancel);
  }
  expect(answered).toEqual(
    rowsAsTyped.map(({ repository, typed, value }) => ({
      refusal: repository === null ? "Write the repository as owner/name." : null,
      sent: repository === null || repository === "clear" ? [] : [{ default_repository: typed }],
      value,
    }))
  );
});

test.each([
  ["Cancel", (user: UserEvent) => user.click(screen.getByRole("button", { name: "Cancel" }))],
  ["Escape", (user: UserEvent) => user.keyboard("{Escape}")],
  ["Save of the same words", (user: UserEvent) => user.keyboard("{Enter}")],
] as const)(
  "%s closes the field of the default repository and sends nothing",
  async (way, leave) => {
    const user = userEvent.setup();
    const patch = replaced(spyOn(api, "patchProject"));
    draw({ projects: async () => [{ ...core, default_repo: "acme/widgets" }] });
    await waitFor(() => expect(setting(REPOSITORY)).toHaveTextContent("acme/widgets"));
    await user.click(await edit(REPOSITORY));
    if (!way.startsWith("Save")) await user.paste("acme/gadgets");
    await leave(user);
    expect(screen.queryByRole("textbox", { name: REPOSITORY })).toBeNull();
    expect(setting(REPOSITORY)).toHaveTextContent("acme/widgets");
    await waitFor(async () => expect(await edit(REPOSITORY)).toHaveFocus());
    expect(patch).not.toHaveBeenCalled();
  }
);

test("a default repository that Dispatch refuses goes back, with the reason and a Retry under it", async () => {
  const user = userEvent.setup();
  const server = projectServer({ ...core, default_repo: "acme/widgets" });
  const patch = replaced(spyOn(api, "patchProject"))
    .mockImplementation(server.patch)
    .mockRejectedValueOnce(
      new ApiError(403, { code: "OAUTH_SCOPE_REQUIRED", error: "this needs the settings scope" })
    );
  draw({ projects: server.list });
  await save(user, REPOSITORY, "acme/gadgets");
  expect(await inSetting(REPOSITORY).findByRole("alert")).toHaveTextContent(
    "this needs the settings scope"
  );
  expect(setting(REPOSITORY)).toHaveTextContent("acme/widgets");
  await user.click(inSetting(REPOSITORY).getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(setting(REPOSITORY)).toHaveTextContent("acme/gadgets"));
  expect(inSetting(REPOSITORY).queryByRole("alert")).toBeNull();
  expect(patch).toHaveBeenCalledTimes(2);
});

test("while a default repository is being saved it shows, and Edit opens no second field", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<never>();
  replaced(spyOn(api, "patchProject")).mockReturnValue(answer.promise);
  draw();
  await save(user, REPOSITORY, "acme/gadgets");
  expect(setting(REPOSITORY)).toHaveTextContent("acme/gadgets");
  const held = (await edit(REPOSITORY)) as HTMLButtonElement;
  expect(held).toHaveAttribute("aria-busy", "true");
  expect(heldNotDisabled(held, `Edit ${REPOSITORY}`)).toBe(true);
  await user.click(held);
  expect(screen.queryByRole("textbox", { name: REPOSITORY })).toBeNull();
  await act(async () => answer.reject(new ApiError(403, { code: "FORBIDDEN", error: "no" })));
});

test.each(lateEndings)(
  "a default assignee whose save %s is said to be not confirmed",
  async (_ending, { end, stopped }) => {
    const patch = replaced(spyOn(api, "patchProject")).mockRejectedValue(
      unanswered("/api/v2/projects/CORE")
    );
    const { client } = draw();
    await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
    jest.useFakeTimers();
    try {
      await pick(userOnFakeClock(), ASSIGNEE, "bob");
      await end(client, patch);
      expect(inSetting(ASSIGNEE).getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the default assignee", "saved", { method: "PATCH", stopped })
      );
    } finally {
      realClock();
    }
  }
);

test("the address of a project's daemon is saved without its last slash, and its field gives the focus back", async () => {
  const user = userEvent.setup();
  const server = daemonServer(null);
  const put = replaced(spyOn(api, "putLegionDaemon")).mockImplementation(server.put);
  draw({ daemon: server.get });
  await edit(DAEMON);
  expect(setting(DAEMON)).toHaveTextContent("None");
  await save(user, DAEMON, "http://127.0.0.1:9731/");
  expect(put).toHaveBeenCalledWith("CORE", "http://127.0.0.1:9731", keyedAttempt);
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent("http://127.0.0.1:9731"));
  expect(await edit(DAEMON)).toHaveFocus();
});

test("an empty address takes the project's daemon away", async () => {
  const user = userEvent.setup();
  const server = daemonServer(coreDaemon);
  const remove = replaced(spyOn(api, "deleteLegionDaemon")).mockImplementation(server.remove);
  draw({ daemon: server.get });
  await save(user, DAEMON, "");
  expect(remove).toHaveBeenCalledWith("CORE", keyedAttempt);
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent("None"));
});

test("a daemon's address with a path is refused under the field, and nothing is sent", async () => {
  const user = userEvent.setup();
  const put = replaced(spyOn(api, "putLegionDaemon"));
  draw();
  await save(user, DAEMON, "http://127.0.0.1:9731/legion/v1/state");
  expect(inSetting(DAEMON).getByRole("alert")).toHaveTextContent(
    "Write an http or https address with a host and no path."
  );
  expect(screen.getByRole("textbox", { name: DAEMON })).toHaveValue(
    "http://127.0.0.1:9731/legion/v1/state"
  );
  expect(put).not.toHaveBeenCalled();
});

test("a daemon that Dispatch refuses goes back to the one before, with the reason", async () => {
  const user = userEvent.setup();
  const reason = "this credential names one project and cannot write a deployment setting";
  replaced(spyOn(api, "putLegionDaemon")).mockRejectedValue(
    new ApiError(403, { code: "SCOPE_FORBIDDEN", error: reason })
  );
  draw({ daemon: daemonServer(coreDaemon).get });
  await save(user, DAEMON, "https://daemon.example");
  expect(await inSetting(DAEMON).findByRole("alert")).toHaveTextContent(reason);
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent(coreDaemon.state_url));
});

test("a reader who is not a person sees the daemon and no control for it", async () => {
  draw({ daemon: daemonServer(coreDaemon).get, human: false });
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent(coreDaemon.state_url));
  expect(inSetting(DAEMON).queryByRole("button")).toBeNull();
});

test("a limited member reads each setting of the project and is offered no change that Dispatch would refuse", async () => {
  draw({
    daemon: daemonServer(coreDaemon).get,
    limited: true,
    projects: async () => [{ ...core, default_repo: "acme/widgets" }],
    repositories: async () => [coreRepository],
  });
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent(coreDaemon.state_url));
  await waitFor(() => expect(setting(ASSIGNEE)).toHaveTextContent("alice"));
  expect(setting(REPOSITORY)).toHaveTextContent("acme/widgets");
  expect(await screen.findByRole("row", { name: coreRepository.repo })).toBeVisible();
  await screen.findByText("Limited members see only their own entry and the owner's");
  for (const name of [/^Edit /, /^Add /, /^Refresh /, /^Remove /, pickNamed(ASSIGNEE)]) {
    expect(screen.queryByRole("button", { name })).toBeNull();
  }
});

test("a failed read of who can see the project leaves the other settings open to change", async () => {
  draw({
    access: () => Promise.reject(new ApiError(500, { code: "INTERNAL", error: "boom" })),
    repositories: async () => [coreRepository],
  });
  await screen.findByRole("button", { name: "Retry loading who can see the project" });
  await edit(REPOSITORY);
  await edit(DAEMON);
  await screen.findByRole("button", { name: pickNamed(ASSIGNEE) });
  await screen.findByRole("button", { name: `Refresh ${coreRepository.repo}` });
});

test.each([
  ["save", "https://daemon.example", "https://daemon.example"],
  ["removal", "", "None"],
] as const)(
  "a daemon set elsewhere shows while this page's %s is out, and its late answer does not undo it",
  async (_write, typed, shown) => {
    const user = userEvent.setup();
    const server = daemonServer(coreDaemon);
    const answer = Promise.withResolvers<void>();
    replaced(spyOn(api, "putLegionDaemon")).mockImplementation(async (project, address) => {
      const saved = await server.put(project, address);
      await answer.promise;
      return saved;
    });
    replaced(spyOn(api, "deleteLegionDaemon")).mockImplementation(async () => {
      await server.remove();
      await answer.promise;
    });
    const { client } = draw({
      client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
      daemon: server.get,
    });
    await save(user, DAEMON, typed);
    await waitFor(() => expect(setting(DAEMON)).toHaveTextContent(shown));
    await server.put("CORE", "https://elsewhere.example");
    await act(async () => {
      void client.invalidateQueries({ queryKey: legionDaemonQuery("CORE").queryKey });
      await settle();
    });
    await waitFor(() => expect(setting(DAEMON)).toHaveTextContent("https://elsewhere.example"));
    expect(client.isMutating()).toBe(1);
    await act(async () => answer.resolve());
    await waitFor(() => expect(client.isMutating()).toBe(0));
    await waitFor(() => expect(client.isFetching()).toBe(0));
    expect(setting(DAEMON)).toHaveTextContent("https://elsewhere.example");
  }
);

test("a read of the daemon that is out when its save is answered does not put back the old address", async () => {
  const user = userEvent.setup();
  const server = daemonServer(coreDaemon);
  const answer = Promise.withResolvers<void>();
  const staleRead = Promise.withResolvers<typeof coreDaemon>();
  replaced(spyOn(api, "putLegionDaemon")).mockImplementation(async (project, address) => {
    await answer.promise;
    return server.put(project, address);
  });
  const { client, reads } = draw({
    client: new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } }),
    daemon: server.get,
  });
  await save(user, DAEMON, "https://daemon.example");
  await waitFor(() => expect(setting(DAEMON)).toHaveTextContent("https://daemon.example"));
  reads.daemon.mockReturnValueOnce(staleRead.promise);
  await act(async () => {
    void client.invalidateQueries({ queryKey: legionDaemonQuery("CORE").queryKey });
    await settle();
  });
  await act(async () => answer.resolve());
  await waitFor(() => expect(client.isMutating()).toBe(0));
  await act(async () => {
    staleRead.resolve(coreDaemon);
    await settle();
  });
  await waitFor(() => expect(client.isFetching()).toBe(0));
  expect(setting(DAEMON)).toHaveTextContent("https://daemon.example");
});

test.each(
  lateEndings.flatMap(
    ([ending, late]) =>
      [
        {
          ending,
          ...late,
          method: "PUT",
          said: ["the Legion daemon", "saved"],
          typed: "https://d.example",
        },
        {
          ending,
          ...late,
          method: "DELETE",
          said: ["the removal of the Legion daemon", "made"],
          typed: "",
        },
      ] as const
  )
)(
  "a daemon's $method that $ending is said to be not confirmed",
  async ({ end, method, said: [what, made], stopped, typed }) => {
    const lost = unanswered("/api/v1/projects/CORE/legion/daemon");
    const put = replaced(spyOn(api, "putLegionDaemon")).mockRejectedValue(lost);
    const remove = replaced(spyOn(api, "deleteLegionDaemon")).mockRejectedValue(lost);
    const { client } = draw({
      client: new QueryClient({ defaultOptions: { queries: { retry: false } } }),
      daemon: daemonServer(coreDaemon).get,
    });
    await edit(DAEMON);
    jest.useFakeTimers();
    try {
      await save(userOnFakeClock(), DAEMON, typed);
      await end(client, method === "PUT" ? put : remove);
      expect(inSetting(DAEMON).getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote(what, made, { method, stopped })
      );
    } finally {
      realClock();
    }
  }
);

test("a failed read of the daemon or of the default assignees says so at its setting, and Retry brings it back", async () => {
  const user = userEvent.setup();
  let failing = true;
  const unlessFailing =
    <Row,>(read: () => Promise<Row>) =>
    async () => {
      if (failing) throw new ApiError(500, { code: "INTERNAL", error: "boom" });
      return read();
    };
  draw({
    assignees: unlessFailing(async () => [{ assignee: "alice", project: "CORE" }]),
    daemon: unlessFailing(daemonServer(coreDaemon).get),
  });
  const settings = [
    [DAEMON, "the Legion daemon", coreDaemon.state_url],
    [ASSIGNEE, "the default assignee", "alice"],
  ] as const;
  for (const [label, what] of settings) {
    expect(await inSetting(label).findByText(`Could not load ${what}.`)).toBeVisible();
    expect(setting(label)).not.toHaveTextContent("None");
  }
  failing = false;
  for (const [label, what, value] of settings) {
    await user.click(inSetting(label).getByRole("button", { name: `Retry loading ${what}` }));
    await waitFor(() => expect(setting(label)).toHaveTextContent(value));
    expect(inSetting(label).queryByRole("alert")).toBeNull();
  }
});
