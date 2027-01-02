import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import type { CreateIssueInput, Issue, Project } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the dialog form's own submit, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { listOf, panelOf, pickNamed, textBoxes } from "../../__tests__/list-picks";
import { refusedBeforeKey } from "../../__tests__/refused-before-key";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, type WriteBounds } from "../../api/client";
import { pressIsArmedOwn } from "../../components/focus-place";
import { KeymapProvider } from "../../components/KeymapProvider";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { type EarlyWords, NOTHING_SAID } from "../shell/early-words";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { CreateIssueDialog } from "./CreateIssueDialog";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const projects: Project[] = [
  {
    created_at: "2026-09-10T00:00:00Z",
    key: "CORE",
    name: "Core",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  },
  {
    created_at: "2026-09-10T00:00:00Z",
    key: "OPS",
    name: "Operations",
    open_asks: 0,
    gated_steps: [],
    proven_sessions: false,
  },
];

function issue(input: CreateIssueInput, key: string): Issue {
  return {
    closed_at: null,
    created_at: "2026-09-14T00:00:00Z",
    external_links: [],
    key,
    labels: input.labels ?? [],
    pinned: false,
    priority: null,
    project: input.project,
    rank: "a",
    route: null,
    status: "triage",
    title: input.title,
    updated_at: "2026-09-14T00:00:00Z",
  } as unknown as Issue;
}

function CurrentRoute(): ReactNode {
  const location = useLocation();
  return <output data-testid="current-route">{location.pathname}</output>;
}

interface RenderedDialog {
  queryClient: QueryClient;
  user: UserEvent;
  unmount: () => void;
}

function renderDialog(
  user: UserEvent,
  create: (input: CreateIssueInput, bounds: WriteBounds) => Promise<Issue>,
  path = "/",
  onClose = () => {},
  readProjects: () => Promise<Project[]> = () => Promise.resolve(projects),
  early?: EarlyWords
): RenderedDialog {
  const listProjects = spyOn(api, "listProjects").mockImplementation(readProjects);
  const relatedItems = spyOn(api, "relatedItems").mockResolvedValue({
    outcome: "none",
    related: [],
    search: "keywords_only",
  });
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <CurrentRoute />
          <CreateIssueDialog createIssue={create} early={early} onClose={onClose} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    queryClient,
    user,
    unmount: () => {
      view.unmount();
      queryClient.clear();
      listProjects.mockRestore();
      relatedItems.mockRestore();
    },
  };
}

function refusalOf(control: HTMLElement): string | null {
  const describedBy = control.getAttribute("aria-describedby");
  return describedBy === null ? null : (document.getElementById(describedBy)?.textContent ?? null);
}

async function projectPicked(): Promise<void> {
  const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
  await waitFor(() =>
    expect(trigger).toHaveAccessibleName(`Project ${projects[0]?.key} · ${projects[0]?.name}`)
  );
}

test("preselects the route's project, submits title and spec, and opens the created issue", async () => {
  const calls: CreateIssueInput[] = [];
  let closed = 0;
  const view = renderDialog(
    userEvent.setup(),
    async (input) => {
      calls.push(input);
      return issue(input, "OPS-7");
    },
    "/projects/OPS",
    () => (closed += 1)
  );
  try {
    const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
    await waitFor(() => expect(trigger).toHaveAccessibleName("Project OPS · Operations"));
    const create = screen.getByRole("button", { name: "Create" });
    expect(create.getAttribute("aria-disabled")).toBe("true");
    expect(create).not.toHaveAttribute("disabled");

    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("  Ship the keymap  ");
    expect(create).not.toHaveAttribute("aria-disabled");
    await view.user.click(screen.getByRole("textbox", { name: /Spec/ }));
    await view.user.paste("One line of spec.");
    await view.user.click(create);

    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/OPS-7")
    );
    expect(calls).toEqual([
      { project: "OPS", spec: "One line of spec.", title: "Ship the keymap" },
    ]);
    expect(closed).toBe(1);
  } finally {
    view.unmount();
  }
});

test.each([
  ["Create keeps the focus while the issue is created", "button", "Create", "{Enter}"],
  [
    "Create anyway keeps the focus while the issue is created",
    "button",
    "Create anyway",
    "{Enter}",
  ],
  [
    "Enter in the Title box keeps the focus in the box while the issue is created",
    "textbox",
    "Title",
    "{Enter}",
  ],
  [
    "a modified Enter in the Spec box keeps the focus in the box while the issue is created",
    "textbox",
    "Spec (optional)",
    "{Control>}{Enter}{/Control}",
  ],
] as const)("%s", async (_title, role, name, press) => {
  const answer = Promise.withResolvers<Issue>();
  const sent: CreateIssueInput[] = [];
  const force = name === "Create anyway";
  const view = renderDialog(userEvent.setup(), async (input) => {
    if (force && input.force !== true && sent.length === 0) {
      throw new ApiError(409, {
        code: "POSSIBLE_DUPLICATE",
        error: "Possible duplicate of CORE-1",
      });
    }
    sent.push(input);
    return answer.promise;
  });
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Ship the keymap");
    if (force) {
      await view.user.click(screen.getByRole("button", { name: "Create" }));
      await screen.findByRole("button", { name });
    }
    const pressed = screen.getByRole(role, { name });
    disarm();
    expect(pressIsArmedOwn(pressed)).toBe(false);
    await pressHeld(view.user, pressed, { name, press, sent: () => sent.length });
    expect(pressIsArmedOwn(pressed)).toBe(true);
    expect(sent[0]?.force).toBe(force ? true : undefined);
    if (role === "button") {
      expect(pressed).toHaveTextContent("Creating…");
      expect(pressed).toHaveAttribute("aria-busy", "true");
    }
  } finally {
    const input = sent[0];
    if (input !== undefined) {
      await act(async () => answer.resolve(issue(input, "CORE-7")));
    }
    view.unmount();
  }
});

test("Project keeps the focus when the Enter pressed before the projects came starts the create, and opens no list until the create is answered", async () => {
  const stopFocusFixup = emulateChromiumFocusFixup();
  const answer = Promise.withResolvers<Issue>();
  const read = Promise.withResolvers<Project[]>();
  const sent: CreateIssueInput[] = [];
  const view = renderDialog(
    userEvent.setup(),
    (input) => {
      sent.push(input);
      return answer.promise;
    },
    "/",
    undefined,
    () => read.promise,
    {
      ...NOTHING_SAID,
      caret: { current: null },
      sendsTo: projects[0]?.key,
      text: "Ship the keymap",
    }
  );
  try {
    await view.user.tab({ shift: true });
    const project = screen.getByRole("button", { name: pickNamed("Project") });
    expect(project).toHaveFocus();
    await act(async () => read.resolve(projects));
    await waitFor(() => expect(sent).toHaveLength(1));
    await afterFrameAndTasks();
    expect(project).toHaveFocus();
    expect(project).toHaveAttribute("aria-disabled", "true");
    await view.user.keyboard("{Enter}");
    expect(screen.queryByRole("listbox")).toBeNull();

    await act(async () => answer.reject(new ApiError(400, { error: "the title is taken" })));
    await waitFor(() => expect(project).not.toHaveAttribute("aria-disabled"));
    expect(project).toHaveFocus();
    await view.user.keyboard("{Enter}");
    expect(await screen.findByRole("listbox")).not.toBeNull();
  } finally {
    view.unmount();
    stopFocusFixup();
  }
});

test("Create sends the spec as written, and no spec for whitespace alone", async () => {
  for (const [spec, sent] of [
    ["\n    code\n1) b  \n", { spec: "\n    code\n1) b  \n" }],
    ["   - a\n   - b", { spec: "   - a\n   - b" }],
    [" \n\t\n ", {}],
  ] as const) {
    const calls: CreateIssueInput[] = [];
    const view = renderDialog(userEvent.setup(), async (input) => {
      calls.push(input);
      return issue(input, "CORE-4");
    });
    try {
      await projectPicked();
      await view.user.click(screen.getByRole("textbox", { name: "Title" }));
      await view.user.paste("Keep the spec");
      await view.user.click(screen.getByRole("textbox", { name: /Spec/ }));
      await view.user.paste(spec);
      await view.user.click(screen.getByRole("button", { name: "Create" }));
      await waitFor(() =>
        expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-4")
      );
      expect(calls).toEqual([{ project: "CORE", title: "Keep the spec", ...sent }]);
    } finally {
      view.unmount();
    }
  }
});

test("a key typed in the dialog's first frame lands in its title", async () => {
  const frames = spyOn(window, "requestAnimationFrame").mockImplementation(() => 0);
  let view: RenderedDialog | undefined;
  try {
    view = renderDialog(userEvent.setup(), () =>
      Promise.reject(new Error("this row creates no issue"))
    );
    const title = screen.getByRole<HTMLInputElement>("textbox", { name: "Title" });
    expect(document.activeElement, "the title took no focus as the dialog opened").toBe(title);
    await view.user.keyboard("Fix it");
    expect(title.value, "the keys typed in the dialog's first frame missed its title").toBe(
      "Fix it"
    );
    await projectPicked();
  } finally {
    frames.mockRestore();
    view?.unmount();
  }
});

test("a refused create keeps the dialog and draft, shows the server message, and retries", async () => {
  let attempts = 0;
  const view = renderDialog(userEvent.setup(), async (input) => {
    attempts += 1;
    if (attempts === 1) {
      throw new ApiError(409, { code: "PROJECT_LOCKED", error: "the project is being moved" });
    }
    return issue(input, "CORE-3");
  });
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Flaky create");
    // The form's own submit: user-event has no form for it.
    fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("the project is being moved");
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value).toBe(
      "Flaky create"
    );

    await view.user.click(screen.getByRole("button", { name: "Retry" }));
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-3")
    );
    expect(attempts).toBe(2);
  } finally {
    view.unmount();
  }
});

test("a create answered KEY_COMMITTED drops the draft, says the issue was made, and a second press sends nothing", async () => {
  jest.useFakeTimers();
  let attempts = 0;
  let closed = 0;
  const view = renderDialog(
    userOnFakeClock(),
    async () => {
      attempts += 1;
      throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
    },
    "/",
    () => {
      closed += 1;
    }
  );
  try {
    await projectPicked();
    const title = screen.getByRole<HTMLInputElement>("textbox", { name: "Title" });
    await view.user.click(title);
    await view.user.paste("Made once");
    // The form's own submit: user-event has no form for it.
    fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));

    const made = await screen.findByTestId("landed-without-answer");
    expect(made.textContent).toBe(
      "The issue “Made once” was made, but Dispatch lost its answer, so it may take a moment to appear."
    );
    expect(title.value).toBe("");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(screen.getByTestId("current-route").textContent).toBe("/");

    // The form's own submit again, with the draft gone: user-event has no form for it.
    fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));
    await tick(20);
    expect(attempts).toBe(1);
    expect(closed).toBe(0);
  } finally {
    realClock();
    view.unmount();
  }
});

test("a create answered KEY_COMMITTED leaves nothing to redo in the spec box", async () => {
  const view = renderDialog(userEvent.setup(), async () => {
    throw new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
  });
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Made once");
    const spec = screen.getByRole<HTMLTextAreaElement>("textbox", { name: /Spec/ });
    await view.user.click(spec);
    await view.user.keyboard("abc");
    await view.user.keyboard("{Control>}z{/Control}");
    expect(spec.value).toBe("");
    // The form's own submit: user-event has no form for it.
    fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));
    await screen.findByTestId("landed-without-answer");

    await view.user.click(spec);
    await view.user.keyboard("{Control>}{Shift>}z{/Shift}{/Control}");
    expect(spec.value).toBe("");
  } finally {
    view.unmount();
  }
});

test("a possible duplicate names the candidate and Create anyway forces the create", async () => {
  const calls: CreateIssueInput[] = [];
  const view = renderDialog(userEvent.setup(), async (input) => {
    calls.push(input);
    if (input.force !== true) {
      throw new ApiError(409, {
        code: "POSSIBLE_DUPLICATE",
        error: "possible duplicate of CORE-1: Calibrate the astrolabe",
      });
    }
    return issue(input, "CORE-2");
  });
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Astrolabe calibration");
    await view.user.click(screen.getByRole("button", { name: "Create" }));

    const alert = await screen.findByRole("alert");
    expect(alert).toHaveTextContent("CORE-1");
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    await view.user.click(screen.getByRole("button", { name: "Create anyway" }));

    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-2")
    );
    expect(calls.map((call) => call.force)).toEqual([undefined, true]);
  } finally {
    view.unmount();
  }
});

test("Cancel closes the dialog and files nothing, and it is not held while a create is out", async () => {
  const answer = Promise.withResolvers<Issue>();
  const calls: CreateIssueInput[] = [];
  let closed = 0;
  const view = renderDialog(
    userEvent.setup(),
    async (input) => {
      calls.push(input);
      return answer.promise;
    },
    "/",
    () => (closed += 1)
  );
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Astrolabe calibration");
    const cancel = screen.getByRole("button", { name: "Cancel" });
    await view.user.click(cancel);
    expect(closed).toBe(1);
    expect(calls).toEqual([]);

    await view.user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByRole("button", { name: "Creating…" })).toHaveAttribute(
      "aria-disabled",
      "true"
    );
    expect(cancel).not.toHaveAttribute("aria-disabled");
    expect(cancel).not.toHaveAttribute("aria-busy");
    await view.user.click(cancel);
    expect(closed).toBe(2);
    expect(calls).toHaveLength(1);
  } finally {
    const input = calls[0];
    if (input !== undefined) await act(async () => answer.resolve(issue(input, "CORE-2")));
    view.unmount();
  }
});

test("the duplicate notice stays while the create that Create anyway sent is out", async () => {
  const answer = Promise.withResolvers<Issue>();
  const calls: CreateIssueInput[] = [];
  const view = renderDialog(userEvent.setup(), async (input) => {
    calls.push(input);
    if (input.force !== true) {
      throw new ApiError(409, {
        code: "POSSIBLE_DUPLICATE",
        error: "possible duplicate of CORE-1: Calibrate the astrolabe",
      });
    }
    return answer.promise;
  });
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Astrolabe calibration");
    await view.user.click(screen.getByRole("button", { name: "Create" }));
    expect(await screen.findByRole("alert")).toHaveTextContent("CORE-1");

    await view.user.click(screen.getByRole("button", { name: "Create anyway" }));
    await waitFor(() => expect(calls.map((call) => call.force)).toEqual([undefined, true]));
    expect(screen.getByRole("alert")).toHaveTextContent("possible duplicate of CORE-1");
  } finally {
    const input = calls[1];
    if (input !== undefined) await act(async () => answer.resolve(issue(input, "CORE-2")));
    view.unmount();
  }
});

test.each([
  { label: "Title", name: "Title", press: "{Enter}", role: "textbox" },
  { label: /^Spec/, name: "Spec", press: "{Control>}{Enter}{/Control}", role: "textbox" },
  { label: "Create", name: "Create", press: "{Enter}", role: "button" },
] as const)(
  "$name, held while the create is out, keeps the focus, and a second press sends nothing",
  async ({ label, name, press, role }) => {
    const calls: CreateIssueInput[] = [];
    const answer = Promise.withResolvers<Issue>();
    const view = renderDialog(userEvent.setup(), (input) => {
      calls.push(input);
      return answer.promise;
    });
    try {
      await projectPicked();
      await view.user.click(screen.getByRole("textbox", { name: "Title" }));
      await view.user.paste("Held create");
      await pressHeld(view.user, screen.getByRole(role, { name: label }), {
        name,
        press,
        sent: () => calls.length,
      });
    } finally {
      await act(async () =>
        answer.resolve(issue(calls[0] ?? { project: "CORE", title: "Held create" }, "CORE-9"))
      );
      view.unmount();
    }
  }
);

test("pressing Create with no title writes nothing and keeps focus on Create", async () => {
  const createIssue = mock(async (input: CreateIssueInput) => issue(input, "CORE-9"));
  const view = renderDialog(userEvent.setup(), createIssue);
  try {
    await projectPicked();
    const create = screen.getByRole("button", { name: "Create" });
    await view.user.click(create);
    expect(create).toHaveFocus();
    await view.user.keyboard("{Enter}");
    await act(async () => {});
    expect(createIssue).not.toHaveBeenCalled();
    expect(create).toHaveFocus();
  } finally {
    view.unmount();
  }
});

test("the Create issue dialog's Project list holds a text box that narrows the projects, and a pick files the issue there", async () => {
  const calls: CreateIssueInput[] = [];
  let closed = 0;
  const view = renderDialog(
    userEvent.setup(),
    async (input) => {
      calls.push(input);
      return issue(input, "OPS-8");
    },
    "/projects/CORE",
    () => (closed += 1)
  );
  try {
    const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
    await waitFor(() => expect(trigger).toHaveAccessibleName("Project CORE · Core"));
    const before = new Set(textBoxes());
    await view.user.click(trigger);
    await waitFor(() =>
      expect(screen.queryAllByRole("option", { name: /^OPS\b/ }).length).toBeGreaterThan(0)
    );
    const own = textBoxes().filter((box) => !before.has(box));
    expect(own, "the Project list holds no text box of its own").toHaveLength(1);
    const list = listOf(own[0] as HTMLElement);
    expect(within(list).getByRole("option", { name: /^CORE\b/ })).toHaveAttribute(
      "aria-selected",
      "true"
    );
    await view.user.type(own[0] as HTMLElement, "oper");
    await waitFor(() =>
      expect(
        within(list).queryAllByRole("option", { name: /^CORE\b/ }),
        `"oper" leaves CORE in the Project list`
      ).toHaveLength(0)
    );
    await view.user.keyboard("{Escape}");
    expect(screen.queryByRole("listbox", { name: "Project options" })).toBeNull();
    expect(screen.getByRole("dialog", { name: "Create issue" })).toBeTruthy();
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveAccessibleName("Project CORE · Core");
    expect(closed).toBe(0);

    await view.user.click(trigger);
    await view.user.click(within(panelOf(trigger)).getByRole("option", { name: /^OPS\b/ }));
    expect(trigger).toHaveFocus();
    expect(trigger).toHaveAccessibleName("Project OPS · Operations");

    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Crane check");
    await view.user.click(screen.getByRole("button", { name: "Create" }));
    await waitFor(() => expect(calls).toEqual([{ project: "OPS", title: "Crane check" }]));
  } finally {
    view.unmount();
  }
});

test("the Create issue dialog's Project list says its projects are loading, then that they could not be loaded, and never that there are none", async () => {
  const read = Promise.withResolvers<Project[]>();
  const view = renderDialog(
    userEvent.setup(),
    async (input) => issue(input, "CORE-9"),
    "/",
    () => {},
    () => read.promise
  );
  try {
    const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
    await view.user.click(trigger);
    const panel = panelOf(trigger);
    expect(within(panel).getByRole("listbox")).toHaveTextContent("Loading projects…");
    expect(within(panel).queryByText("No projects yet")).toBeNull();

    await act(async () => {
      read.reject(new Error("projects unreachable"));
      await read.promise.catch(() => undefined);
    });
    expect(await within(panel).findByText("Could not load projects.")).toBeTruthy();
    expect(within(panel).queryByText("Loading projects…")).toBeNull();
    expect(within(panel).queryByText("No projects yet")).toBeNull();
  } finally {
    view.unmount();
  }
});

test("with no project picked, Create refuses and the dialog files nothing", async () => {
  for (const [state, readProjects] of [
    ["still being read", () => new Promise<Project[]>(() => {})],
    ["failed", () => Promise.reject(new Error("projects unreachable"))],
    ["empty", () => Promise.resolve([])],
  ] as const) {
    const calls: CreateIssueInput[] = [];
    const view = renderDialog(
      userEvent.setup(),
      async (input) => {
        calls.push(input);
        return issue(input, "CORE-9");
      },
      "/",
      () => {},
      readProjects
    );
    try {
      const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
      if (state !== "still being read") {
        await waitFor(() => expect(trigger).toHaveTextContent("Choose a project"));
      }
      expect(trigger, `with the projects ${state}`).not.toHaveAccessibleName(/·/);
      await view.user.click(screen.getByRole("textbox", { name: "Title" }));
      await view.user.paste("Nowhere to file");
      const create = screen.getByRole("button", { name: "Create" });
      expect(create, `with the projects ${state}`).toHaveAttribute("aria-disabled", "true");
      expect(create, `with the projects ${state}`).not.toHaveAttribute("disabled");
      expect(refusalOf(create), `with the projects ${state}`).toBe(
        "Pick a project and write a title."
      );
      // as unpressable.
      fireEvent.click(create);
      // The form's own submit: user-event has no form for it.
      fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));
      await act(async () => {});
      expect(calls, `with the projects ${state}`).toEqual([]);
    } finally {
      view.unmount();
    }
  }
});

test("Create refused by an empty draft keeps focus, sends nothing and says why", async () => {
  const calls: CreateIssueInput[] = [];
  const view = renderDialog(userEvent.setup(), async (input) => {
    calls.push(input);
    return issue(input, "CORE-3");
  });
  try {
    await projectPicked();
    const create = screen.getByRole("button", { name: "Create" });
    create.focus();
    // user-event will not click what it reads as unpressable, which is the row's subject.
    fireEvent.click(create);

    expect(calls).toEqual([]);
    expect(document.activeElement).toBe(create);
    expect(refusalOf(create)).toBe("Pick a project and write a title.");
    expect(create).toHaveAttribute("title", "Pick a project and write a title.");
    expect(screen.getAllByText("Pick a project and write a title.")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("Create anyway refused by a cleared title keeps focus, sends nothing and says why", async () => {
  const calls: CreateIssueInput[] = [];
  const view = renderDialog(userEvent.setup(), async (input) => {
    calls.push(input);
    throw new ApiError(409, {
      code: "POSSIBLE_DUPLICATE",
      error: "possible duplicate of CORE-1: Calibrate the astrolabe",
    });
  });
  try {
    await projectPicked();
    const title = screen.getByRole("textbox", { name: "Title" });
    // Create: user-event has no form for a press it reads as unpressable.
    fireEvent.change(title, { target: { value: "Astrolabe calibration" } });
    fireEvent.click(screen.getByRole("button", { name: "Create" }));
    await screen.findByRole("alert");
    fireEvent.change(title, { target: { value: "" } });

    const anyway = screen.getByRole("button", { name: "Create anyway" });
    anyway.focus();
    // A press on a control the refusal already holds, with the focus the line above set.
    fireEvent.click(anyway);

    expect(calls).toHaveLength(1);
    expect(document.activeElement).toBe(anyway);
    expect(refusalOf(anyway)).toBe("Pick a project and write a title.");
    expect(anyway).toHaveAttribute("title", "Pick a project and write a title.");
    expect(screen.getAllByText("Pick a project and write a title.")).toHaveLength(1);
  } finally {
    view.unmount();
  }
});

test("a create the reader stopped says Retry asks again under its key, not that it failed", async () => {
  jest.useFakeTimers();
  const view = renderDialog(userOnFakeClock(), () =>
    Promise.reject(new NetworkError("/api/v1/issues", new TypeError("Failed to fetch")))
  );
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Flaky create");
    // The form's own submit: user-event has no form for it.
    fireEvent.submit(screen.getByRole("dialog", { name: "Create issue" }));
    await stopTheLateWrite(view.queryClient);
    expect(screen.getByRole("alert").querySelector("p")?.textContent).toBe(
      stoppedWriteNote("the new issue", "made", {
        method: "POST",
        stopped: new SendStoppedError(),
      })
    );
  } finally {
    realClock();
    view.unmount();
  }
});

test("a create in doubt gives Dispatch's last answer, and offers no Retry once Dispatch has refused it for good", async () => {
  jest.useFakeTimers();
  const endings = [
    new NetworkError("/api/v1/issues", new TypeError("Failed to fetch")),
    refusedBeforeKey(),
    new ApiError(413, { code: "CAP_EXCEEDED", error: "the spec is too large" }),
  ];
  const view = renderDialog(userOnFakeClock(), async (_input, bounds) => {
    bounds.sent?.({ method: "POST", path: "/api/v1/issues" });
    throw endings.shift();
  });
  const unsure = "Dispatch has not confirmed the new issue: it may have been made.";
  const said = () => screen.getByRole("alert").querySelector("p")?.textContent;
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Flaky create");
    await view.user.click(screen.getByRole("button", { name: "Create" }));
    await tick(2_000);
    expect(said()).toBe(
      `${unsure} Dispatch's last answer: "This attempt was forbidden". With a Retry, it can be made twice.`
    );

    await view.user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(endings).toEqual([]);
    expect(said()).toBe(`${unsure} Dispatch's last answer: "the spec is too large".`);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Create" })).toBeInTheDocument();
  } finally {
    view.unmount();
    realClock();
  }
});

test("a possible duplicate after a doubt says both, also while Create anyway is out, and what Create anyway ends with keeps the doubt", async () => {
  jest.useFakeTimers();
  const duplicate = "This looks like CORE-7 Flaky create.";
  const forced = Promise.withResolvers<Issue>();
  const answers = [
    () => Promise.reject(new NetworkError("/api/v1/issues", new TypeError("Failed to fetch"))),
    () => Promise.reject(refusedBeforeKey()),
    () => Promise.reject(new ApiError(409, { code: "POSSIBLE_DUPLICATE", error: duplicate })),
    () => forced.promise,
  ];
  const sent: CreateIssueInput[] = [];
  const view = renderDialog(userOnFakeClock(), (input, bounds) => {
    sent.push(input);
    bounds.sent?.({ method: "POST", path: "/api/v1/issues" });
    return answers.shift()?.() ?? Promise.reject(new Error("one create too many"));
  });
  const unsure = "Dispatch has not confirmed the new issue: it may have been made.";
  try {
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Flaky create");
    await view.user.click(screen.getByRole("button", { name: "Create" }));
    await tick(2_000);
    await view.user.click(screen.getByRole("button", { name: "Retry" }));
    await tick(0);
    expect(sent).toHaveLength(3);
    expect(screen.getByText(`${unsure} ${duplicate}`)).toBeInTheDocument();

    await view.user.click(screen.getByRole("button", { name: "Create anyway" }));
    await tick(0);
    expect(sent.at(-1)).toMatchObject({ force: true });
    expect(screen.getByText(`${unsure} ${duplicate}`)).toBeInTheDocument();

    await act(async () => forced.reject(refusedBeforeKey()));
    await tick(0);
    expect(screen.getByRole("alert").textContent).toStartWith(
      `${unsure} Dispatch's last answer: "This attempt was forbidden".`
    );
  } finally {
    view.unmount();
    realClock();
  }
});
