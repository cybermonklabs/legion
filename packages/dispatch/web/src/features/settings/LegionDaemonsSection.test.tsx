import { afterEach, beforeAll, expect, jest, type Mock, spyOn, test } from "bun:test";
import type { AuthenticatedUser, LegionSetting, Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the in-the-step row submits and checks in one synchronous step, which user-event has no form for
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { realClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { expectWords, focusedName, pressHeld } from "../../__tests__/held-press";
import { expectKept, noAnswer, refusal } from "../../__tests__/kept-page";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { listOf, pickFromLabelled, textBoxes } from "../../__tests__/list-picks";
import { pauseRead, resumeReads } from "../../__tests__/paused-read";
import { TABLE_SHELL } from "../../__tests__/table-shell";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { legionDaemonQuery, projectsQuery } from "../../api/queries";
import { DispatchQueryClient } from "../../api/query-client";
import { refreshQueries } from "../../api/query-refresh";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { LegionDaemonsSection } from "./LegionDaemonsSection";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const spies: { mockRestore(): void }[] = [];

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
});

const setting: LegionSetting = {
  created_by: { id: "alice", kind: "user" },
  project: "ACME",
  state_url: "http://127.0.0.1:9731",
  updated_at: "2026-11-03T05:04:00Z",
};

interface LegionServer {
  get(project: string): Promise<LegionSetting | null>;
  put(project: string, stateUrl: string): Promise<LegionSetting>;
  remove(project: string): Promise<void>;
}

function legionServer(initial: readonly LegionSetting[]): LegionServer {
  let rows = initial.map((row) => ({ ...row }));
  return {
    get: async (project: string): Promise<LegionSetting | null> => {
      const row = rows.find((one) => one.project === project);
      return row === undefined ? null : { ...row };
    },
    put: async (project: string, stateUrl: string): Promise<LegionSetting> => {
      const saved: LegionSetting = {
        ...setting,
        project,
        state_url: stateUrl,
        updated_at: "2026-11-04T06:00:00Z",
      };
      rows = [...rows.filter((row) => row.project !== project), saved];
      return { ...saved };
    },
    remove: async (project: string): Promise<void> => {
      rows = rows.filter((row) => row.project !== project);
    },
  };
}

function projectsOf(...keys: readonly string[]): Project[] {
  return keys.map((key) => ({
    created_at: "2026-09-01T00:00:00Z",
    gated_steps: [],
    key,
    name: key,
    open_asks: 0,
    proven_sessions: false,
  }));
}

async function renderSection(
  server: LegionServer,
  human = true,
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  nextSection = true
) {
  const whoAmI = spyOn(api, "whoAmI").mockResolvedValue(
    human
      ? { event_head: "0", kind: "user", login: "alice" }
      : ({ event_head: "0", kind: "agent", login: "alice" } as unknown as AuthenticatedUser)
  );
  const getLegionDaemon = spyOn(api, "getLegionDaemon").mockImplementation(server.get);
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projectsOf("ACME", "CORE"));
  spies.push(whoAmI, getLegionDaemon, listProjects);
  spies.push({ mockRestore: () => queryClient.clear() });
  render(
    <QueryClientProvider client={queryClient}>
      <main>
        <LegionDaemonsSection />
        {nextSection ? <button type="button">Next section</button> : null}
      </main>
    </QueryClientProvider>
  );
  return within(await screen.findByRole("region", { name: "Legion" }));
}

test("every project that names a daemon is a row of its own", async () => {
  const section = await renderSection(
    legionServer([setting, { ...setting, project: "CORE", state_url: "https://daemon.example" }])
  );

  expect(await section.findByRole("cell", { name: "ACME" })).toBeDefined();
  expect(section.getByRole("cell", { name: "http://127.0.0.1:9731" })).toBeDefined();
  expect(section.getByRole("cell", { name: "https://daemon.example" })).toBeDefined();
  expect(section.queryByText("No project names a Legion daemon yet.")).toBeNull();
});

test("a deployment where no project names a daemon says so", async () => {
  const section = await renderSection(legionServer([]));

  expect(await section.findByText("No project names a Legion daemon yet.")).toBeDefined();
});

test("the section says Dispatch reads a daemon whole only to start or check its record", async () => {
  const section = await renderSection(legionServer([]));

  expect(
    await section.findByText(
      /Dispatch reads the daemon's whole state only to start that record or to check what it recorded; it does not poll the daemon on a timer\./
    )
  ).toBeDefined();
});

test("a project whose daemon cannot be read is said under the other daemons, and takes neither them nor the form away", async () => {
  const server = legionServer([setting]);
  const section = await renderSection({
    ...server,
    get: (project) =>
      project === "CORE"
        ? Promise.reject(new ApiError(503, { code: "UNAVAILABLE", error: "try again" }))
        : server.get(project),
  });

  expect(await section.findByText("Couldn't load the Legion daemons.")).toBeInTheDocument();
  expect(section.getByRole("cell", { name: "ACME" })).toBeInTheDocument();
  expect(section.getByLabelText("Legion daemon state URL")).toBeInTheDocument();
});

test.each([
  ["is read", undefined],
  ["gets no answer", noAnswer()],
  ["is refused", refusal()],
])(
  "the daemon of a project added while the section is open, whose first read is out and then %s, takes no row and keeps the URL box in use",
  async (_end, failure) => {
    const user = userEvent.setup();
    const added = { ...setting, project: "NEW", state_url: "https://new.example" };
    const server = legionServer([setting, added]);
    const asked = Promise.withResolvers<void>();
    const read = Promise.withResolvers<void>();
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    spies.push({ mockRestore: emulateChromiumFocusFixup() });
    const section = await renderSection(
      {
        ...server,
        get: async (project) => {
          if (project !== "NEW") return server.get(project);
          asked.resolve();
          await read.promise;
          return server.get(project);
        },
      },
      true,
      client
    );
    const box = await section.findByLabelText("Legion daemon state URL");
    await user.click(box);
    await user.keyboard("https://dae");
    const expectInUse = () => {
      expect(section.getByRole("cell", { name: "http://127.0.0.1:9731" })).toBeInTheDocument();
      expect(section.queryByText("Loading Legion daemons…")).toBeNull();
      expect(section.getByLabelText("Legion daemon state URL")).toBe(box);
      expect(focusedName(box, "the URL box")).toBe("the URL box");
      expect(box).toHaveValue("https://dae");
    };
    const listProjects = api.listProjects as unknown as Mock<typeof api.listProjects>;
    listProjects.mockResolvedValue(projectsOf("ACME", "CORE", "NEW"));
    await act(() => client.invalidateQueries({ queryKey: projectsQuery().queryKey }));
    await act(() => asked.promise);
    await afterFrameAndTasks();
    expectInUse();

    if (failure === undefined) {
      await act(async () => read.resolve());
      expect(await section.findByRole("cell", { name: "https://new.example" })).toBeInTheDocument();
      expect(section.queryByRole("alert")).toBeNull();
    } else {
      await act(async () => read.reject(failure));
      const alert = await section.findByRole("alert");
      expect(alert).toHaveTextContent("Couldn't load the Legion daemons.");
      expect(
        section.getByRole("table").compareDocumentPosition(alert) &
          Node.DOCUMENT_POSITION_FOLLOWING,
        "the error stands below the table"
      ).toBeTruthy();
    }
    await afterFrameAndTasks();
    expectInUse();
  }
);

test("a project added where no project names a daemon says the daemons are loading until its daemon is read", async () => {
  const read = Promise.withResolvers<void>();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const section = await renderSection(
    {
      ...legionServer([]),
      get: async (project) => {
        if (project === "NEW") await read.promise;
        return null;
      },
    },
    true,
    client
  );
  await section.findByText("No project names a Legion daemon yet.");
  const listProjects = api.listProjects as unknown as Mock<typeof api.listProjects>;
  listProjects.mockResolvedValue(projectsOf("ACME", "CORE", "NEW"));
  await act(() => client.invalidateQueries({ queryKey: projectsQuery().queryKey }));
  expect(await section.findByText("Loading Legion daemons…")).toBeInTheDocument();
  expect(section.queryByText("No project names a Legion daemon yet.")).toBeNull();

  await act(async () => read.resolve());
  expect(await section.findByText("No project names a Legion daemon yet.")).toBeInTheDocument();
});

test("naming a project's daemon sends the PUT and lists what the server stored", async () => {
  const user = userEvent.setup();
  const server = legionServer([]);
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(server);

  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9731");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));

  await waitFor(() =>
    expect(putLegionDaemon).toHaveBeenLastCalledWith("ACME", "http://127.0.0.1:9731", keyedAttempt)
  );
  expect(await section.findByRole("cell", { name: "http://127.0.0.1:9731" })).toBeDefined();
  expect(section.getByLabelText("Legion daemon state URL")).toHaveProperty("value", "");
});

test("Save Legion daemon keeps the focus, and its form, through its own refresh that gets no answer after an earlier read was paused, and its live event's read", async () => {
  const user = userEvent.setup();
  const server = legionServer([setting]);
  const written = Promise.withResolvers<void>();
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(
    async (project, stateUrl) => {
      await written.promise;
      return server.put(project, stateUrl);
    }
  );
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const section = await renderSection(server, true, client);
  const key = legionDaemonQuery("ACME").queryKey;
  const read = Promise.withResolvers<LegionSetting>();
  const stopFixup = emulateChromiumFocusFixup();
  spies.push(putLegionDaemon, { mockRestore: resumeReads }, { mockRestore: stopFixup });
  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9732");
  const save = section.getByRole("button", { name: "Save Legion daemon" });
  act(() => save.focus());
  const getLegionDaemon = api.getLegionDaemon as unknown as Mock<typeof api.getLegionDaemon>;
  let reads = 0;
  getLegionDaemon.mockImplementation(async (project) => {
    if (project !== "ACME") return server.get(project);
    reads += 1;
    return reads === 1 ? server.get(project) : read.promise;
  });
  await user.keyboard("{Enter}");
  await waitFor(() => expect(putLegionDaemon).toHaveBeenCalledTimes(1));
  await pauseRead(client, key);
  await act(async () => written.resolve());
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(save).toHaveFocus();

  resumeReads();
  await waitFor(() => expect(reads).toBe(2));
  refreshQueries(client, [{ queryKey: key }]);
  const eventRead = Promise.withResolvers<LegionSetting>();
  read.promise.catch(() => undefined);
  getLegionDaemon.mockReturnValueOnce(eventRead.promise);
  await act(async () => read.reject(noAnswer()));
  await screen.findByText("Could not refresh the Legion daemons. Showing what was last loaded.");
  await afterFrameAndTasks();
  expectKept("the Legion daemons", save, "Save Legion daemon");

  await act(async () =>
    eventRead.resolve({ ...setting, project: "ACME", state_url: "http://127.0.0.1:9732" })
  );
  await waitFor(() => expect(screen.queryByText(/Could not refresh the Legion/)).toBeNull());
  await afterFrameAndTasks();
  expect(focusedName(save, "Save Legion daemon")).toBe("Save Legion daemon");
});

test("Save Legion daemon keeps the focus, and its form, when Dispatch refuses the refresh after it", async () => {
  const user = userEvent.setup();
  const server = legionServer([setting]);
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(server.put);
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const section = await renderSection(server, true, client);
  const stopFixup = emulateChromiumFocusFixup();
  spies.push(putLegionDaemon, { mockRestore: stopFixup });
  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9732");
  const save = section.getByRole("button", { name: "Save Legion daemon" });
  act(() => save.focus());
  const getLegionDaemon = api.getLegionDaemon as unknown as Mock<typeof api.getLegionDaemon>;
  const refused = Promise.withResolvers<LegionSetting>();
  getLegionDaemon.mockReturnValue(refused.promise);
  await user.keyboard("{Enter}");
  await waitFor(() => expect(putLegionDaemon).toHaveBeenCalledTimes(1));
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  await act(async () => refused.reject(new ApiError(403, { error: "no" })));
  await section.findByText("Couldn't load the Legion daemons.");
  await afterFrameAndTasks();
  expect(section.queryByRole("cell", { name: "http://127.0.0.1:9732" })).toBeNull();
  expect(focusedName(save, "Save Legion daemon")).toBe("Save Legion daemon");
});

type ReachPress = (
  user: UserEvent,
  writes: {
    readonly put: Mock<typeof api.putLegionDaemon>;
    readonly remove: Mock<typeof api.deleteLegionDaemon>;
  }
) => Promise<HTMLElement>;

async function heldAnswer<T>(answer: () => T | Promise<T>): Promise<T> {
  await frameAndTasks();
  await frameAndTasks();
  return answer();
}

async function fillDaemon(user: UserEvent): Promise<HTMLElement> {
  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(screen.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9732");
  return screen.getByRole("button", { name: "Save Legion daemon" });
}

const PRESSES_READ_AFTER: readonly (readonly [string, number, string, ReachPress])[] = [
  ["Save Legion daemon", 403, "Save Legion daemon", fillDaemon],
  [
    "Save Legion daemon, saved before,",
    404,
    "Save Legion daemon",
    (user, { put }) => {
      put.mockImplementation(() =>
        heldAnswer<never>(() => {
          throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
        })
      );
      return fillDaemon(user);
    },
  ],
  [
    "Enter in the daemon's URL",
    403,
    "Legion daemon state URL",
    async (user) => {
      await fillDaemon(user);
      return screen.getByLabelText("Legion daemon state URL");
    },
  ],
  [
    "Remove of the second daemon",
    404,
    "Remove the Legion daemon of ACME",
    () => screen.findByRole("button", { name: "Remove the Legion daemon of CORE" }),
  ],
  [
    "Retry of a refused daemon save",
    403,
    "Save Legion daemon",
    async (user, { put }) => {
      put.mockRejectedValueOnce(refusal());
      await user.click(await fillDaemon(user));
      return screen.findByRole("button", { name: "Retry" });
    },
  ],
  [
    "Retry of a refused daemon removal",
    404,
    "Save Legion daemon",
    async (user, { remove }) => {
      remove.mockRejectedValueOnce(refusal());
      await user.click(
        await screen.findByRole("button", { name: "Remove the Legion daemon of CORE" })
      );
      return screen.findByRole("button", { name: "Retry" });
    },
  ],
];

test.each(PRESSES_READ_AFTER)(
  "after %s the form stays when Dispatch answers the read after it with %i, and the focus rests on %s, then and when the list answers",
  async (_press, status, rests, reach) => {
    const user = userEvent.setup();
    const server = legionServer([setting, { ...setting, project: "CORE" }]);
    const writes = {
      put: spyOn(api, "putLegionDaemon").mockImplementation((project, url) =>
        heldAnswer(() => server.put(project, url))
      ),
      remove: spyOn(api, "deleteLegionDaemon").mockImplementation((project) =>
        heldAnswer(() => server.remove(project))
      ),
    };
    const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    spies.push(...Object.values(writes), { mockRestore: emulateChromiumFocusFixup() });
    await renderSection(server, true, client, false);
    const pressed = await reach(user, writes);
    await afterFrameAndTasks();
    const getLegionDaemon = api.getLegionDaemon as unknown as Mock<typeof api.getLegionDaemon>;
    const reads = getLegionDaemon.mock.calls.length;
    const refused = Promise.withResolvers<LegionSetting>();
    getLegionDaemon.mockReturnValue(refused.promise);
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(getLegionDaemon.mock.calls.length).toBeGreaterThan(reads));
    await afterFrameAndTasks();
    await afterFrameAndTasks();
    const form = screen.getByLabelText("Legion daemon state URL");
    await act(async () => refused.reject(new ApiError(status, { error: "not yours" })));
    await screen.findByText("Couldn't load the Legion daemons.");
    await afterFrameAndTasks();
    expect(form.isConnected).toBe(true);
    expect(document.activeElement).toHaveAccessibleName(rests);
    const sent = writes.put.mock.calls.length + writes.remove.mock.calls.length;
    getLegionDaemon.mockImplementation(server.get);
    await act(async () => void client.invalidateQueries());
    await waitFor(() => expect(screen.queryByText("Couldn't load the Legion daemons.")).toBeNull());
    await afterFrameAndTasks();
    expect(form.isConnected).toBe(true);
    expect(document.activeElement).toHaveAccessibleName(rests);
    expect(writes.put.mock.calls.length + writes.remove.mock.calls.length).toBe(sent);
  }
);

test("removing a project's daemon sends the DELETE and drops its row", async () => {
  const user = userEvent.setup();
  const server = legionServer([setting]);
  const deleteLegionDaemon = spyOn(api, "deleteLegionDaemon").mockImplementation(server.remove);
  spies.push(deleteLegionDaemon);
  const section = await renderSection(server);

  await user.click(
    await section.findByRole("button", { name: "Remove the Legion daemon of ACME" })
  );

  await waitFor(() => expect(deleteLegionDaemon).toHaveBeenLastCalledWith("ACME", keyedAttempt));
  expect(await section.findByText("No project names a Legion daemon yet.")).toBeDefined();
});

test.each([
  {
    label: "Save Legion daemon",
    role: "button",
    saveWords: "Saving Legion daemon…",
    start: undefined,
  },
  {
    label: "Legion daemon state URL",
    role: "textbox",
    saveWords: "Saving Legion daemon…",
    start: undefined,
  },
  {
    label: "Remove the Legion daemon of CORE",
    role: "button",
    saveWords: "Save Legion daemon",
    start: "Remove the Legion daemon of ACME",
  },
] as const)(
  "$label, held while a write of the section is out, keeps the focus, a second press sends nothing, and only a save changes the words of Save until the refusal",
  async ({ label, role, saveWords, start }) => {
    const user = userEvent.setup();
    const refused = new ApiError(403, { code: "FORBIDDEN", error: "no" });
    const answer = Promise.withResolvers<never>();
    const writes = [
      spyOn(api, "putLegionDaemon").mockReturnValue(answer.promise),
      spyOn(api, "deleteLegionDaemon").mockReturnValue(answer.promise),
    ];
    spies.push(...writes);
    const section = await renderSection(
      legionServer([setting, { ...setting, project: "CORE", state_url: "https://daemon.example" }])
    );
    const expectRemoveOf = (project: string) => {
      const name = `Remove the Legion daemon of ${project}`;
      expectWords(section.getByRole("button", { name }), { name, words: "Remove" });
    };
    try {
      await section.findByRole("cell", { name: "CORE" });
      await pickFromLabelled(user, "Legion project", "ACME · ACME");
      await user.click(section.getByLabelText("Legion daemon state URL"));
      await user.paste("http://127.0.0.1:9731");
      const save = section.getByRole("button", { name: "Save Legion daemon" });
      const pressed = section.getByRole(role, { name: label });
      await pressHeld(user, pressed, {
        name: label,
        sent: () => writes.reduce((count, write) => count + write.mock.calls.length, 0),
        start: start === undefined ? undefined : section.getByRole("button", { name: start }),
      });
      expect(role === "button" ? pressed : save).toHaveAttribute("aria-busy", "true");
      expectWords(save, { words: saveWords });
      expectRemoveOf("CORE");

      await act(async () => answer.reject(refused));
      await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
      expectWords(save, { words: "Save Legion daemon" });
      expectRemoveOf("ACME");
    } finally {
      await act(async () => answer.reject(refused));
    }
  }
);

test.each([
  {
    name: "Remove the Legion daemon of CORE",
    retryWords: "Retry",
    saveWords: "Save Legion daemon",
  },
  { name: "Save Legion daemon", retryWords: "Retry", saveWords: "Saving Legion daemon…" },
  { name: "Retry", retryWords: "Retrying…", saveWords: "Saving Legion daemon…" },
])(
  "after a refused save, while the write of a press of $name is out, Retry is held and says $retryWords, and Save says $saveWords",
  async ({ name, retryWords, saveWords }) => {
    const user = userEvent.setup();
    const refused = new ApiError(403, { code: "FORBIDDEN", error: "no" });
    const answer = Promise.withResolvers<never>();
    const put = spyOn(api, "putLegionDaemon")
      .mockRejectedValueOnce(refused)
      .mockReturnValue(answer.promise);
    const remove = spyOn(api, "deleteLegionDaemon").mockReturnValue(answer.promise);
    spies.push(put, remove);
    const section = await renderSection(legionServer([setting, { ...setting, project: "CORE" }]));
    try {
      const save = await fillDaemon(user);
      await user.click(save);
      const retry = await section.findByRole("button", { name: "Retry" });
      await user.click(section.getByRole("button", { name }));
      await waitFor(() => expect(put.mock.calls.length + remove.mock.calls.length).toBe(2));
      expect(retry).toHaveAttribute("aria-disabled", "true");
      expectWords(retry, { words: retryWords });
      expectWords(save, { words: saveWords });

      await act(async () => answer.reject(refused));
      await waitFor(() => expect(save).not.toHaveAttribute("aria-disabled"));
      expectWords(section.getByRole("button", { name: /^Retr/ }), { words: "Retry" });
      expectWords(save, { words: "Save Legion daemon" });
    } finally {
      await act(async () => answer.reject(refused));
    }
  }
);

test("a refusal the server made is shown as the server wrote it, and the row goes back", async () => {
  const user = userEvent.setup();
  const server = legionServer([]);
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockRejectedValue(
    new ApiError(403, {
      code: "SCOPE_FORBIDDEN",
      error: "this credential names one project and cannot write a deployment setting",
    })
  );
  spies.push(putLegionDaemon);
  const section = await renderSection(server);

  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9731");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));

  await waitFor(() =>
    expect(section.getByRole("alert").textContent).toContain(
      "this credential names one project and cannot write a deployment setting"
    )
  );
  expect(section.getByText("No project names a Legion daemon yet.")).toBeDefined();
});

test("a refused save for a project whose daemon could not be read adds no row", async () => {
  const user = userEvent.setup();
  const server = legionServer([setting]);
  const words = "this credential cannot write a deployment setting";
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockRejectedValue(
    new ApiError(403, { code: "SCOPE_FORBIDDEN", error: words })
  );
  spies.push(putLegionDaemon);
  const section = await renderSection({
    ...server,
    get: (project) => (project === "CORE" ? Promise.reject(noAnswer()) : server.get(project)),
  });
  await section.findByText("Couldn't load the Legion daemons.");

  await pickFromLabelled(user, "Legion project", "CORE · CORE");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9732");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));

  await section.findByText(words, { exact: false });
  await afterFrameAndTasks();
  expect(section.getByRole("cell", { name: "ACME" })).toBeInTheDocument();
  expect(section.queryByRole("cell", { name: "CORE" })).toBeNull();
});

test("a URL with a path is refused by the field, in the words the route uses", async () => {
  const user = userEvent.setup();
  const server = legionServer([]);
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(server);

  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9731/legion/v1/state");
  expect(section.getByLabelText("Legion daemon state URL")).toHaveAttribute(
    "title",
    "http://127.0.0.1:9731/legion/v1/state"
  );
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));

  expect((await section.findByRole("alert")).textContent).toContain(
    "state_url must be an absolute http(s) URL with a host and no path"
  );
  expect(section.queryByRole("button", { name: "Retry" })).toBeNull();
  expect(putLegionDaemon).not.toHaveBeenCalled();
});

test("with no project picked, Save Legion daemon files nothing and says to choose a project", async () => {
  const user = userEvent.setup();
  const server = legionServer([]);
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(server);

  expect(await section.findByLabelText("Legion project")).toHaveTextContent("Choose a project");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("http://127.0.0.1:9731");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));
  await act(async () => {});
  expect(putLegionDaemon, "a daemon was saved for no project").not.toHaveBeenCalled();
  expect(section.getByRole("alert")).toHaveTextContent("Choose a project.");

  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  expect(section.queryByRole("alert")).toBeNull();
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));
  await waitFor(() =>
    expect(putLegionDaemon).toHaveBeenLastCalledWith("ACME", "http://127.0.0.1:9731", keyedAttempt)
  );
  expect(putLegionDaemon).toHaveBeenCalledTimes(1);
});

test("the Legion daemon's project list holds a text box that narrows its projects", async () => {
  const user = userEvent.setup();
  const section = await renderSection(legionServer([]));

  const trigger = await section.findByLabelText("Legion project");
  const before = new Set(textBoxes());
  await user.click(trigger);
  const own = textBoxes().filter((box) => !before.has(box));
  expect(own, "the Legion project list holds no text box of its own").toHaveLength(1);
  const box = own[0] as HTMLElement;
  expect(box).toHaveAccessibleName("Search projects");
  const list = listOf(box);
  expect(within(list).getAllByRole("option")).toHaveLength(2);
  await user.type(box, "co");
  await waitFor(() =>
    expect(
      within(list).queryAllByRole("option", { name: /^ACME\b/ }),
      `"co" leaves ACME in the Legion project list`
    ).toHaveLength(0)
  );
  expect(
    within(list)
      .getAllByRole("option")
      .map((option) => option.textContent)
  ).toEqual(["CORE · CORE"]);
});

test.each(lateEndings)(
  "a daemon save %s says Retry sends it again, not that it failed",
  async (_ending, { end, stopped }) => {
    const putLegionDaemon = spyOn(api, "putLegionDaemon").mockRejectedValue(
      new NetworkError("/api/v1/projects/ACME/legion/daemon", new TypeError("Failed to fetch"))
    );
    spies.push(putLegionDaemon);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const section = await renderSection(legionServer([]), true, queryClient);
    await pickFromLabelled(userEvent.setup(), "Legion project", "ACME · ACME");

    jest.useFakeTimers();
    try {
      const user = userOnFakeClock();
      await user.click(section.getByLabelText("Legion daemon state URL"));
      await user.paste("http://127.0.0.1:9731");
      await user.click(section.getByRole("button", { name: "Save Legion daemon" }));
      await end(queryClient, putLegionDaemon);

      expect(section.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the Legion daemon of ACME", "saved", {
          method: "PUT",
          stopped,
        })
      );
    } finally {
      realClock();
    }
  }
);

test.each(lateEndings)(
  "a daemon removal %s says Retry makes it again, not that it failed",
  async (_ending, { end, stopped }) => {
    const deleteLegionDaemon = spyOn(api, "deleteLegionDaemon").mockRejectedValue(
      new NetworkError("/api/v1/projects/ACME/legion/daemon", new TypeError("Failed to fetch"))
    );
    spies.push(deleteLegionDaemon);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const section = await renderSection(legionServer([setting]), true, queryClient);
    const remove = await section.findByRole("button", { name: "Remove the Legion daemon of ACME" });

    jest.useFakeTimers();
    try {
      const user = userOnFakeClock();
      await user.click(remove);
      await end(queryClient, deleteLegionDaemon);

      expect(section.getByRole("alert").querySelector("p")?.textContent).toBe(
        stoppedWriteNote("the removal of ACME's Legion daemon", "made", {
          method: "DELETE",
          stopped,
        })
      );
    } finally {
      realClock();
    }
  }
);

test("a reader who is not a person is shown the daemons and offered no control", async () => {
  const section = await renderSection(legionServer([setting]), false);

  expect(await section.findByRole("cell", { name: "http://127.0.0.1:9731" })).toBeDefined();
  expect(section.queryByLabelText("Legion daemon state URL")).toBeNull();
  expect(section.queryByLabelText("Legion project")).toBeNull();
  expect(section.queryByRole("button", { name: "Save Legion daemon" })).toBeNull();
  expect(section.queryByRole("button", { name: "Remove the Legion daemon of ACME" })).toBeNull();
});

test("the daemons' box takes tabindex -1 while a person's row draws Remove", async () => {
  const section = await renderSection(legionServer([setting]));
  const remove = await section.findByRole("button", { name: "Remove the Legion daemon of ACME" });
  expect(remove.closest(TABLE_SHELL)?.getAttribute("tabindex")).toBe("-1");
});

test("the daemons' box takes no tabindex for a reader who is not a person", async () => {
  const reader = await renderSection(legionServer([setting]), false);
  const url = await reader.findByRole("cell", { name: "http://127.0.0.1:9731" });
  expect(url.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
});

test("the daemons' box takes no tabindex while no project names a daemon", async () => {
  const section = await renderSection(legionServer([]));
  const empty = await section.findByText("No project names a Legion daemon yet.");
  expect(empty.closest(TABLE_SHELL)?.hasAttribute("tabindex")).toBe(false);
});

function heldWrites(
  server: LegionServer,
  { savedFirst = false }: { readonly savedFirst?: boolean } = {}
): {
  answer: () => void;
  holdReads: () => void;
  reads: string[];
  releaseRead: () => void;
  releaseReads: () => void;
  server: LegionServer;
} {
  const reads: string[] = [];
  const answer = Promise.withResolvers<void>();
  const heldReads: (() => void)[] = [];
  let holding = false;
  return {
    answer: () => answer.resolve(),
    holdReads: () => {
      holding = true;
    },
    reads,
    releaseRead: () => heldReads.shift()?.(),
    releaseReads: () => {
      holding = false;
      for (const release of heldReads.splice(0)) release();
    },
    server: {
      get: async (project) => {
        reads.push(project);
        const row = await server.get(project);
        if (holding) {
          const released = Promise.withResolvers<void>();
          heldReads.push(released.resolve);
          await released.promise;
        }
        return row;
      },
      put: async (project, stateUrl) => {
        if (savedFirst) {
          const saved = await server.put(project, stateUrl);
          await answer.promise;
          return saved;
        }
        await answer.promise;
        return server.put(project, stateUrl);
      },
      remove: async (project) => {
        if (savedFirst) {
          await server.remove(project);
          await answer.promise;
          return;
        }
        await answer.promise;
        return server.remove(project);
      },
    },
  };
}

function shownUrls(): (string | null)[] {
  return Array.from(
    document.querySelectorAll("[data-legion-daemon-url]"),
    (cell) => cell.textContent
  );
}

async function fillDaemonForm(url: string) {
  const user = userEvent.setup();
  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(screen.getByLabelText("Legion daemon state URL"));
  await user.paste(url);
}

test("another browser's daemon of the project shows while this page's save is out, and the save's late answer does not undo it", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = legionServer([setting]);
  const held = heldWrites(server, { savedFirst: true });
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(held.server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(held.server, true, queryClient);

  await section.findByRole("cell", { name: "http://127.0.0.1:9731" });
  await fillDaemonForm("https://daemon.example");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));
  await waitFor(() =>
    expect(putLegionDaemon).toHaveBeenCalledWith("ACME", "https://daemon.example", keyedAttempt)
  );
  expect(shownUrls()).toEqual(["https://daemon.example"]);

  await server.put("ACME", "https://elsewhere.example");
  const asked = held.reads.length;
  await act(async () => {
    void queryClient.invalidateQueries({ queryKey: legionDaemonQuery("ACME").queryKey });
    await settle();
  });
  expect(held.reads.slice(asked)).toContain("ACME");
  await waitFor(() => expect(shownUrls()).toEqual(["https://elsewhere.example"]));
  expect(queryClient.isMutating()).toBe(1);

  await act(async () => {
    held.answer();
  });
  await waitFor(() => expect(queryClient.isMutating()).toBe(0));
  await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  expect(shownUrls()).toEqual(["https://elsewhere.example"]);
});

test("another browser's daemon of the project shows while this page's removal is out, and the removal's late answer does not undo it", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const server = legionServer([setting]);
  const held = heldWrites(server, { savedFirst: true });
  const deleteLegionDaemon = spyOn(api, "deleteLegionDaemon").mockImplementation(
    held.server.remove
  );
  spies.push(deleteLegionDaemon);
  const section = await renderSection(held.server, true, queryClient);

  await user.click(
    await section.findByRole("button", { name: "Remove the Legion daemon of ACME" })
  );
  await waitFor(() => expect(deleteLegionDaemon).toHaveBeenCalledWith("ACME", keyedAttempt));
  expect(shownUrls()).toEqual([]);

  await server.put("ACME", "https://elsewhere.example");
  const asked = held.reads.length;
  await act(async () => {
    void queryClient.invalidateQueries({ queryKey: legionDaemonQuery("ACME").queryKey });
    await settle();
  });
  expect(held.reads.slice(asked)).toContain("ACME");
  await waitFor(() => expect(shownUrls()).toEqual(["https://elsewhere.example"]));
  expect(queryClient.isMutating()).toBe(1);
  const remove = section.getByRole("button", { name: /the Legion daemon of ACME$/ });
  expectWords(remove, { name: "Removing the Legion daemon of ACME", words: "Removing…" });

  await act(async () => {
    held.answer();
  });
  await waitFor(() => expect(queryClient.isMutating()).toBe(0));
  await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  expect(shownUrls()).toEqual(["https://elsewhere.example"]);
  expectWords(remove, { name: "Remove the Legion daemon of ACME", words: "Remove" });
});

test("a daemon's save is in the project's query in the step of the press", async () => {
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const held = heldWrites(legionServer([setting]));
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(held.server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(held.server, true, queryClient);

  await section.findByRole("cell", { name: "http://127.0.0.1:9731" });
  await fillDaemonForm("https://daemon.example");
  // The form's own submit, and the check in the same step: user-event has no form for it.
  fireEvent.submit(
    section.getByLabelText("Legion daemon state URL").closest("form") as HTMLFormElement
  );
  expect(queryClient.getQueryData(legionDaemonQuery("ACME").queryKey)).toMatchObject({
    project: "ACME",
    state_url: "https://daemon.example",
  });

  await act(async () => {
    held.answer();
  });
  await waitFor(() => expect(queryClient.isMutating()).toBe(0));
  await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  expect(shownUrls()).toEqual(["https://daemon.example"]);
});

test("a read of a project out when its daemon's save is answered does not put back the old URL", async () => {
  const user = userEvent.setup();
  const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const held = heldWrites(legionServer([setting]));
  const putLegionDaemon = spyOn(api, "putLegionDaemon").mockImplementation(held.server.put);
  spies.push(putLegionDaemon);
  const section = await renderSection(held.server, true, queryClient);

  await section.findByRole("cell", { name: "http://127.0.0.1:9731" });
  await pickFromLabelled(user, "Legion project", "ACME · ACME");
  await user.click(section.getByLabelText("Legion daemon state URL"));
  await user.paste("https://daemon.example");
  await user.click(section.getByRole("button", { name: "Save Legion daemon" }));
  await waitFor(() =>
    expect(putLegionDaemon).toHaveBeenCalledWith("ACME", "https://daemon.example", keyedAttempt)
  );

  held.holdReads();
  await act(async () => {
    void queryClient.invalidateQueries({ queryKey: legionDaemonQuery("ACME").queryKey });
    await settle();
  });
  await act(async () => {
    held.answer();
  });
  await waitFor(() =>
    expect(section.getByLabelText("Legion daemon state URL")).toHaveProperty("value", "")
  );
  expect(shownUrls()).toEqual(["https://daemon.example"]);

  await act(async () => {
    held.releaseRead();
    await settle();
  });
  expect(shownUrls()).toEqual(["https://daemon.example"]);

  await act(async () => {
    held.releaseReads();
    await settle();
  });
  await waitFor(() => expect(queryClient.isFetching()).toBe(0));
  expect(shownUrls()).toEqual(["https://daemon.example"]);
});
