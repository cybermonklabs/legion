import { beforeAll, expect, jest, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: this file keeps fireEvent for the dialog form's own submit, which user-event has no form for
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { MemoryRouter, useLocation } from "react-router-dom";

import { expectKeptInPendingChanges } from "../../__tests__/beside-shell";
import { realClock, tick } from "../../__tests__/fake-clock";
import { pressHeld } from "../../__tests__/held-press";
import { listOf, panelOf, pickNamed, textBoxes } from "../../__tests__/list-picks";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import type { CreateIssueInput, Issue, Project } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { SAME_KEY_RETRY_WORDS } from "../writes/write-words";
import { CreateIssueDialog } from "./CreateIssueDialog";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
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

/** The dialog as the shell mounts it (`app.tsx`): drawn while open and unmounted once it closes,
 *  which a create still out goes on past, and opened again, as a fresh mount, by the shell's New
 *  issue. */
function ShellDialog({
  create,
  onClose,
  onMadeUnanswered,
}: {
  readonly create: (input: CreateIssueInput) => Promise<Issue>;
  readonly onClose: () => void;
  readonly onMadeUnanswered: ((press: CreateIssueInput) => void) | undefined;
}): ReactNode {
  const [open, setOpen] = useState(true);
  return open ? (
    <CreateIssueDialog
      createIssue={create}
      onClose={() => {
        setOpen(false);
        onClose();
      }}
      onMadeUnanswered={onMadeUnanswered}
    />
  ) : (
    <button onClick={() => setOpen(true)} type="button">
      New issue
    </button>
  );
}

/** The dialog as the shell mounts it, beside the shell's pending writes, its project list and its
 *  related-item check answered here; `readProjects` answers the project list, at once by
 *  default. */
function renderDialog(
  user: UserEvent,
  create: (input: CreateIssueInput) => Promise<Issue>,
  {
    path = "/",
    onClose = () => {},
    onMadeUnanswered,
    readProjects = () => Promise.resolve(projects),
  }: {
    readonly path?: string;
    readonly onClose?: () => void;
    readonly onMadeUnanswered?: (press: CreateIssueInput) => void;
    readonly readProjects?: () => Promise<Project[]>;
  } = {}
) {
  const listProjects = spyOn(api, "listProjects").mockImplementation(readProjects);
  // Answer the dialog's related-item check here instead of reaching the network.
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
          <ShellDialog create={create} onClose={onClose} onMadeUnanswered={onMadeUnanswered} />
          <PendingWritesIndicator />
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

/** The reason a refused control carries, as a reader meets it: the text of the line its
 *  `aria-describedby` names. */
function refusalOf(control: HTMLElement): string | null {
  const describedBy = control.getAttribute("aria-describedby");
  return describedBy === null ? null : (document.getElementById(describedBy)?.textContent ?? null);
}

/** Waits until the project read has answered and the dialog has picked its first project: the
 *  Project list's trigger is drawn at once with no project, and Create does nothing while no
 *  project is picked. */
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
    { onClose: () => (closed += 1), path: "/projects/OPS" }
  );
  try {
    const trigger = await screen.findByRole("button", { name: pickNamed("Project") });
    await waitFor(() => expect(trigger).toHaveAccessibleName("Project OPS · Operations"));
    const create = screen.getByRole("button", { name: "Create" });
    // With no title there is nothing to create: Create is held, not disabled.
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

// A 5xx is no verdict: the write is tried again under its key on its own. Dispatch's refusal is
// one, so the dialog keeps the draft, says why, and Retry asks again.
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

// Dispatch made the issue and lost its answer (`409 KEY_COMMITTED`): the dialog has no issue to
// open, so it lets go of the draft and says what was made - and a second press, with the draft
// gone, sends nothing, where the old draft would have made a second issue.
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
    {
      onClose: () => {
        closed += 1;
      },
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

// While the create is out, the field or the button the reader submitted from is held -
// `aria-disabled`, and a field read-only - never disabled (`pressHeld`). A disabled control drops
// the focus to the page's body in a browser, out of the open modal dialog. So the pressed control
// keeps the focus through the create, and a second press sends nothing.
test.each([
  { label: "Title", name: "Title", press: "{Enter}", role: "textbox" },
  { label: /^Spec/, name: "Spec", press: "{Control>}{Enter}{/Control}", role: "textbox" },
  { label: "Create", name: "Create", press: "{Enter}", role: "button" },
] as const)(
  "$name, held while the create is out, keeps the focus, and a second press sends nothing",
  async ({ label, name, press, role }) => {
    const calls: CreateIssueInput[] = [];
    // The create's answer, held until the case gives it inside `act`.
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

// INFRA-3135, R3: "Every list of options a reader picks from holds a text box that narrows the
// options." The Create issue dialog's Project is such a list: its options are every project,
// which grow with the deployment. Opened inside the dialog, it holds a text box of its own, and a
// word typed into it leaves only the projects that match. Escape there closes the list alone,
// with the focus back on its trigger inside the dialog; a pick sets the project the issue is
// filed in, and puts the focus back on the trigger too.
test("the Create issue dialog's Project list holds a text box that narrows the projects, and a pick files the issue there", async () => {
  const calls: CreateIssueInput[] = [];
  let closed = 0;
  const view = renderDialog(
    userEvent.setup(),
    async (input) => {
      calls.push(input);
      return issue(input, "OPS-8");
    },
    { onClose: () => (closed += 1), path: "/projects/CORE" }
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

// INFRA-3135, round 12: a list whose read is out or failed says so. While the projects are being
// read the Project list says they are loading, and after the read failed that they could not be
// loaded, and it never calls an unread list empty.
test("the Create issue dialog's Project list says its projects are loading, then that they could not be loaded, and never that there are none", async () => {
  const read = Promise.withResolvers<Project[]>();
  const view = renderDialog(userEvent.setup(), async (input) => issue(input, "CORE-9"), {
    readProjects: () => read.promise,
  });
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

// The Project list is no longer disabled while it has no project to offer, so it can say why;
// that lets nobody file an issue in no project. With no project picked - the read still out,
// failed, or answering none - Create refuses whatever the title, by `aria-disabled` with its
// reason and never `disabled` (`RefusableButton`): a press of it sends nothing, and the form's
// own submit sends nothing.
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
      { readProjects }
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
      // A press on a control the refusal already holds: user-event will not click what it reads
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

// A draft with no title cannot be filed, so Create refuses it: it stays in the tab order, where
// a greyed-out button would have dropped out of it, sends nothing, and says what is missing.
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
    // A press on a control the refusal already holds, with the focus the line above set:
    // user-event will not click what it reads as unpressable, which is the row's subject.
    fireEvent.click(create);

    expect(calls).toEqual([]);
    expect(document.activeElement).toBe(create);
    expect(refusalOf(create)).toBe("Pick a project and write a title.");
  } finally {
    view.unmount();
  }
});

// The duplicate's override is refused by the same empty draft, and the same way: the title
// cleared after the refusal leaves nothing to file.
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
    // The title field's own `change`, written and then cleared, and presses on a refused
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
  } finally {
    view.unmount();
  }
});

// A create the reader stopped may have made the issue: the dialog says so, and that its Retry
// asks again under the create's key (`retryLast`), rather than a failure it cannot know of.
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
    // The alert's paragraph, without its Retry button's name.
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

/** Types `title` and presses Create, then waits for the create's first attempt to go out. */
async function createOut(user: UserEvent, title: string, attempts: () => number): Promise<void> {
  await projectPicked();
  await user.click(screen.getByRole("textbox", { name: "Title" }));
  await user.paste(title);
  await user.click(screen.getByRole("button", { name: "Create" }));
  await waitFor(() => expect(attempts()).toBeGreaterThan(0));
}

// A create that keeps trying never holds the reader in its dialog, and the shell's Stop trying
// for it is in reach once they have closed it. The shell unmounts the dialog on close
// (`app.tsx`), and the create goes on: stopped once the dialog has gone, it stays in the shell's
// Pending changes, which says it may have been made, with Retry and Discard, since no dialog is
// left to say so.
test("a create stopped after its dialog closed stays in the shell's pending writes, saying it may have been made", async () => {
  jest.useFakeTimers();
  let attempts = 0;
  const view = renderDialog(userOnFakeClock(), () => {
    attempts += 1;
    return Promise.reject(new NetworkError("/api/v1/issues", new TypeError("Failed to fetch")));
  });
  try {
    await createOut(view.user, "Closed over", () => attempts);
    await view.user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();

    await stopTheLateWrite(view.queryClient);
    const pending = expectKeptInPendingChanges(
      "Not saved: New issue “Closed over” — Dispatch has not confirmed it."
    );
    expect(pending).toHaveTextContent(SAME_KEY_RETRY_WORDS.before);
    expect(screen.queryByRole("dialog")).toBeNull();
  } finally {
    realClock();
    view.unmount();
  }
});

// Dispatch's refusal of a create whose dialog the reader closed while it was out is the shell's
// to show, in its Pending changes with Retry and Discard, in Dispatch's words.
test("a create refused after its dialog closed stays in the shell's pending writes, in Dispatch's words", async () => {
  const out = Promise.withResolvers<Issue>();
  let attempts = 0;
  const view = renderDialog(userEvent.setup(), () => {
    attempts += 1;
    return out.promise;
  });
  try {
    await createOut(view.user, "Closed over", () => attempts);
    await view.user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();

    await act(async () => {
      out.reject(
        new ApiError(409, { code: "PROJECT_LOCKED", error: "the project is being moved" })
      );
    });
    await waitFor(() =>
      expectKeptInPendingChanges("Not saved: New issue “Closed over” — the project is being moved")
    );
    expect(screen.getByTestId("current-route").textContent).toBe("/");
    expect(attempts).toBe(1);
  } finally {
    view.unmount();
  }
});

// Dispatch made the issue the reader closed the dialog over, and lost its answer
// (`409 KEY_COMMITTED`). No dialog is left to say so, so the dialog tells its host what was
// made, for the shell to say outside it (`app.tsx`'s status corner).
test("a create that lands with no answer after its dialog closed tells the host its press", async () => {
  const out = Promise.withResolvers<Issue>();
  let attempts = 0;
  const made: CreateIssueInput[] = [];
  const view = renderDialog(
    userEvent.setup(),
    () => {
      attempts += 1;
      return out.promise;
    },
    { onMadeUnanswered: (press) => made.push(press) }
  );
  try {
    await createOut(view.user, "Closed over", () => attempts);
    await view.user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();

    await act(async () => {
      out.reject(new ApiError(409, { code: "KEY_COMMITTED", error: "already made" }));
    });
    await waitFor(() => expect(made).toEqual([{ project: "CORE", title: "Closed over" }]));
    expect(screen.queryByRole("region", { name: "Pending changes" })).toBeNull();
    expect(screen.getByTestId("current-route").textContent).toBe("/");
  } finally {
    view.unmount();
  }
});

// A landing closes only the dialog that sent it. The reader closed the dialog while its create
// was out and opened it again, a fresh mount, to write another draft; the first create then
// lands with its answer. The new issue opens, and the dialog the reader opened again stays open
// with its draft, since it sent nothing.
test("a create that lands after its dialog closed opens its issue and leaves a dialog opened again since open with its draft", async () => {
  const out = Promise.withResolvers<Issue>();
  const sent: CreateIssueInput[] = [];
  let closed = 0;
  const view = renderDialog(
    userEvent.setup(),
    (input) => {
      sent.push(input);
      return out.promise;
    },
    {
      onClose: () => {
        closed += 1;
      },
    }
  );
  try {
    await createOut(view.user, "Closed over", () => sent.length);
    await view.user.click(screen.getByRole("button", { name: "Cancel" }));
    expect(closed).toBe(1);
    await view.user.click(screen.getByRole("button", { name: "New issue" }));
    await projectPicked();
    await view.user.click(screen.getByRole("textbox", { name: "Title" }));
    await view.user.paste("Second draft");

    const first = sent[0];
    if (first === undefined) throw new Error("the first create was not sent");
    await act(async () => {
      out.resolve(issue(first, "CORE-7"));
    });
    await waitFor(() =>
      expect(screen.getByTestId("current-route").textContent).toBe("/issues/CORE-7")
    );
    expect(
      screen.queryByRole("dialog", { name: "Create issue" }),
      "the first create's landing closed the dialog opened again since"
    ).not.toBeNull();
    expect(screen.getByRole<HTMLInputElement>("textbox", { name: "Title" }).value).toBe(
      "Second draft"
    );
    expect(closed).toBe(1);
    expect(sent).toHaveLength(1);
  } finally {
    view.unmount();
  }
});
