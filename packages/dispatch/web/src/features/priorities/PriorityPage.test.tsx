import { afterEach, beforeAll, expect, jest, setSystemTime, spyOn, test } from "bun:test";
import { ISSUE_TITLE_MAX, type Issue, type IssueSummary } from "@legion/contracts";
import type {
  PatchPriorityInput,
  PrioritiesV2,
  Priority,
  PriorityAct,
  PriorityRow,
} from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: the click below leaves the page with the focus still in the title's field, which user-event has no form for: its click moves the focus first, and the field's blur would write before the page goes.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import userEvent from "@testing-library/user-event";
import { Link, MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { appQueryClient } from "../../__tests__/app-query-client";
import { BeforeEffectsOfRead, stepBeforeEffects } from "../../__tests__/before-effects";
import { displayTree } from "../../__tests__/display-trees";
import { jump, onFakeClock, settle } from "../../__tests__/fake-clock";
import { afterFrameAndTasks, frameAndTasks } from "../../__tests__/frames";
import { issue as pickedIssue, pickIn, shownBy } from "../../__tests__/issue-picks";
import { expectKept, expectReplaced, noAnswer, refusal } from "../../__tests__/kept-page";
import { keptWrites } from "../../__tests__/kept-sends-harness";
import { pickNamed } from "../../__tests__/list-picks";
import { prioritiesAnswer } from "../../__tests__/priorities-answer";
import { recordedEditors, selectText, writeAtEnd } from "../../__tests__/recorded-editors";
import {
  answerIssuePatches,
  answerPriorityPatches,
  namesStored,
  PRIORITY_DESCRIPTION_CHANGED,
  PRIORITY_TITLE_CHANGED,
} from "../../__tests__/send-answers";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { ApiError, api, priorityPatchRequest } from "../../api/client";
import {
  advancesIssuesQuery,
  listingFirstPageQuery,
  prioritiesQuery,
  priorityHistoryQuery,
} from "../../api/queries";
import { KeymapProvider } from "../../components/KeymapProvider";
import type { CreateEditor, EditorHandle } from "../doc/editor";
import { DocumentRuntime } from "../doc/runtime";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issuePageOf, pageRequests, readsWhole } from "../project/issue-page-fixture";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { writesOf } from "../writes/useWrites";
import { SAVE_AFTER_MS } from "./InPlaceField";
import { PriorityPage } from "./PriorityPage";
import { PRIORITIES_PATH } from "./priority-routes";

function Landed() {
  return <output data-testid="landed">{useLocation().pathname}</output>;
}

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function priority(id: string, overrides: Partial<PriorityRow> = {}): PriorityRow {
  return {
    id,
    title: `Priority ${id}`,
    description: "",
    owner: "BET and LINUX controllers",
    rank: id,
    state: "live",
    made_at: "2026-11-10T09:00:00Z",
    made_by: { kind: "user", id: "alice" },
    work: {
      by_status: null,
      claimed: 0,
      closed_last_7_days: 0,
      newest_event_at: null,
      open_asks: 0,
    },
    ...overrides,
  };
}

function issue(key: string, advances: string[] = []): IssueSummary {
  return {
    key,
    advances: advances.map((id) => ({ id, inherited: false })),
    advances_revision: 0,
    title: `Work ${key}`,
    status: "in_progress",
    priority: null,
    priority_from: null,
    resolved_priority: null,
    rank: key,
    labels: [],
    parent: null,
    blocked_by: [],
    needs: [],
    assignee: null,
    claim: null,
    components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
    route: null,
    repo: null,
    resolved_repo: null,
    due_date: null,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    last_seq: 2,
    open_asks: 0,
    progress: { tasks: null, children: null },
    primary_artifact_id: "spec",
    closed_at: null,
    created_by: { kind: "user", id: "alice" },
    created_at: "2026-11-01T00:00:00Z",
    updated_at: "2026-11-01T00:00:00Z",
  };
}

const ROWS: PriorityRow[] = [
  priority("legion-first", { title: "Legion works reliably first", owner: "INFRA controller" }),
  priority("rocq-lean", {
    title: "Rocq and Lean speed work restarted",
    description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again.",
    work: {
      by_status: { in_progress: 2, testing: 1, todo: 11, backlog: 4, icebox: 1 },
      claimed: 1,
      closed_last_7_days: 9,
      newest_event_at: "2026-11-11T08:00:00Z",
      open_asks: 0,
    },
  }),
  priority("runbook", {
    title: "The fleet has a runbook",
    description: "Read [the runbook](https://example.com/runbook) before a roll-out.",
  }),
];

const BODY = prioritiesAnswer(ROWS);

function writtenOver(id: string, overrides: Partial<PriorityRow>): PrioritiesV2 {
  return {
    ...BODY,
    items: ROWS.map((row) => (row.id === id ? { ...row, ...overrides } : row)),
  };
}

const saved = (id: string): Priority => ({
  id,
  title: "Rocq and Lean speed work restarted",
  description: "",
  owner: "",
  rank: "n",
  state: "live",
  made_at: "2026-11-10T09:00:00Z",
  made_by: { kind: "user", id: "alice" },
});

const restores: (() => void)[] = [];
afterEach(() => {
  for (const restore of restores.splice(0)) restore();
  localStorage.clear();
});

function page(
  id = "rocq-lean",
  issues: IssueSummary[] = [],
  writer = true,
  search = "",
  gate?: (options: { readonly offset: number }) => Promise<void>,
  makeClient: () => QueryClient = () =>
    new QueryClient({ defaultOptions: { queries: { retry: false } } }),
  inMain = false
) {
  const priorities = spyOn(api, "listPriorities").mockResolvedValue(BODY);
  const listed = (advances: readonly string[] | undefined) =>
    issues.filter(
      (row) =>
        advances === undefined ||
        (row.advances ?? []).some((relation) => advances.includes(relation.id))
    );
  const listing = spyOn(api, "listIssues").mockImplementation(async (options = {}) =>
    listed(options.advances)
  );
  const pages = spyOn(api, "listIssuePage").mockImplementation(async (options) => {
    if (gate !== undefined && readsWhole(options)) await gate(options);
    return issuePageOf(listed(options.advances), options);
  });
  const state = spyOn(api, "getMyState").mockResolvedValue({});
  const agents = spyOn(api, "listAgents").mockResolvedValue([]);
  const whoami = writer
    ? { event_head: "0", kind: "user" as const, login: "alice" }
    : ({ event_head: "0", kind: "token", login: "ci" } as never);
  const viewer = spyOn(api, "whoAmI").mockResolvedValue(whoami);
  const patch = answerPriorityPatches().mockImplementation(async (id) => saved(id));
  const history = spyOn(api, "listPriorityActs").mockResolvedValue({
    items: [],
    limit: 200,
    offset: 0,
    total: 0,
  });
  const descriptor = Object.getOwnPropertyDescriptor(HTMLElement.prototype, "clientHeight");
  Object.defineProperty(HTMLElement.prototype, "clientHeight", {
    configurable: true,
    get() {
      return this.dataset.testid?.endsWith("-scroll") ? 600 : (descriptor?.get?.call(this) ?? 0);
    },
  });
  const signedIn = () => {
    const app = makeClient();
    app.setQueryData(["whoami"], whoami);
    return app;
  };
  const editors = recordedEditors();
  let opening:
    | { built: Promise<EditorHandle>; release: () => void; result: Promise<EditorHandle> }
    | undefined;
  const createEditor: CreateEditor = (root, options) => {
    const { promise, resolve } = Promise.withResolvers<void>();
    const built = editors.runtime.createEditor(root, options);
    const result = built.then(async (handle) => {
      await promise;
      return handle;
    });
    opening = { built, release: resolve, result };
    return result;
  };
  const runtime = { ...editors.runtime, createEditor };
  const started = () =>
    waitFor(() => {
      if (opening === undefined) throw new Error("The description editor did not start");
      return opening;
    });
  const descriptionBuilt = async () => {
    const { built } = await started();
    await act(async () => {
      await built;
    });
  };
  const description = async () => {
    const { release, result } = await started();
    opening = undefined;
    await act(async () => {
      release();
      await result;
    });
    return editors.named("Description");
  };
  const { beforeEffects, step } = stepBeforeEffects();
  const routes = (
    <Routes>
      <Route element={<PriorityPage />} path="/priorities/:id" />
      <Route
        element={<Link to={`/priorities/${id}`}>Back to the priority</Link>}
        path={PRIORITIES_PATH}
      />
      <Route element={<Landed />} path="*" />
    </Routes>
  );
  const draw = (app: QueryClient) =>
    render(
      <MemoryRouter initialEntries={[`/priorities/${id}${search}`]}>
        <QueryClientProvider client={app}>
          <DocumentRuntime.Provider value={runtime}>
            <KeymapProvider>
              {inMain ? <main>{routes}</main> : routes}
              <PendingWritesIndicator />
              <BeforeEffectsOfRead read={prioritiesQuery()} step={step} />
              <Link to="/priorities/runbook">The runbook's page</Link>
            </KeymapProvider>
          </DocumentRuntime.Provider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  let client = signedIn();
  let view = draw(client);
  restores.push(() => {
    view.unmount();
    opening?.release();
    client.clear();
    for (const spy of [priorities, listing, pages, state, agents, viewer, patch, history])
      spy.mockRestore();
    if (descriptor) Object.defineProperty(HTMLElement.prototype, "clientHeight", descriptor);
    else Reflect.deleteProperty(HTMLElement.prototype, "clientHeight");
  });
  const writtenElsewhere = (overrides: Partial<PriorityRow>) => {
    const written = writtenOver(id, overrides);
    priorities.mockResolvedValue(written);
    act(() => client.setQueryData(prioritiesQuery().queryKey, written));
  };
  const backToPriority = async (user: UserEvent) => {
    await user.click(await screen.findByRole("link", { name: "Back to the priority" }));
    await description();
  };
  const reload = async ({ waitForDescription = true } = {}) => {
    view.unmount();
    client.clear();
    client = signedIn();
    view = draw(client);
    act(() => writesOf(client).resume("alice"));
    if (waitForDescription) await description();
    return client;
  };
  return {
    backToPriority,
    beforeEffects,
    client,
    description,
    descriptionBuilt,
    editors,
    listing,
    pages,
    patch,
    priorities,
    reload,
    view,
    writtenElsewhere,
  };
}

async function pageWithDescriptionEditor(...args: Parameters<typeof page>) {
  const drawn = page(...args);
  await drawn.description();
  return drawn;
}

function titleHeading(): HTMLElement {
  return within(screen.getByTestId("priority-header")).getByRole("heading", { level: 1 });
}

async function openTitle(user: UserEvent): Promise<HTMLTextAreaElement> {
  await user.click(await waitFor(titleHeading));
  return screen.getByRole("textbox", { name: "Title" }) as HTMLTextAreaElement;
}

test("the title is a heading holding the whole title, and no field shows until it is clicked", async () => {
  const user = userEvent.setup();
  const long =
    "Every Legion phase worker reaches a merged pull request without a person's hand in between it";
  const { description, writtenElsewhere } = page();
  await screen.findByRole("link", { name: "‹ Priorities" });
  writtenElsewhere({ title: long });
  const heading = await screen.findByRole("heading", { level: 1, name: long });
  expect(heading.textContent).toBe(long);
  expect(screen.queryByRole("textbox", { name: "Title" })).toBeNull();
  await user.click(heading);
  const title = screen.getByRole("textbox", { name: "Title" }) as HTMLInputElement;
  expect(title.value).toBe(long);
  expect(document.activeElement).toBe(title);
  expect(heading.contains(title)).toBe(true);
  await description();
});

test("the description is a disclosure that closes, and the work fills the page below it", async () => {
  const user = userEvent.setup();
  const { description } = page("rocq-lean", [issue("CORE-1", ["rocq-lean"])]);
  const { box: described } = await description();
  expect(await within(described).findByText("Speedruns run again.")).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Description" }));
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Description" })).toBeNull());
  expect(screen.getByRole("button", { name: "Description, closed" })).toBeDefined();
  expect(await screen.findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  await user.click(screen.getByRole("button", { name: "Description, closed" }));
  expect((await description()).box).toBeDefined();
});

test("the description is the documents' editor, with no action on a selection, and its write is the priority's, as markdown", async () => {
  const user = userEvent.setup();
  const { description, patch } = page();
  const { box, handle } = await description();
  expect(box.classList.contains("ProseMirror")).toBe(true);
  expect(box.getAttribute("contenteditable")).toBe("true");
  expect(
    within(box).getByRole("heading", { name: "Rocq and Lean speed work restarted" })
  ).toBeDefined();
  handle.view.focus();
  selectText(handle, "Speedruns");
  expect(document.querySelector(".dispatch-action-bar")).toBeNull();
  for (const name of ["Comment", "Suggest", "Ask"]) {
    expect(screen.queryByRole("button", { name })).toBeNull();
  }
  writeAtEnd(handle, " More.", "More");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.[0]).toBe("rocq-lean");
  expect(patch.mock.calls[0]?.[1]).toEqual({
    description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again. **More**.\n",
    expected: { description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again." },
  });
  expect(screen.queryByRole("button", { name: /save/i })).toBeNull();
  await user.tab();
  expect(document.activeElement, "Tab alone left the text").toBe(box);
  await user.keyboard("{Control>}m{/Control}");
  await user.tab();
  expect(document.activeElement, "Control+M and then Tab did not leave the text").not.toBe(box);
  expect(patch).toHaveBeenCalledTimes(1);
});

test("the reader's description kept beside the editor outlives the disclosure closing, and is written when they use it", async () => {
  const user = userEvent.setup();
  const { description, editors, patch, writtenElsewhere } = page();
  const { handle } = await description();
  handle.view.focus();
  writeAtEnd(handle, " Mine.");
  writtenElsewhere({ description: "Written elsewhere." });
  const notice = () =>
    screen.queryByRole("alert", { name: "Description, changed by another person" });
  expect(notice()).not.toBeNull();
  await user.click(screen.getByRole("button", { name: "Description" }));
  expect(screen.getByRole("button", { name: "Description, closed" })).toBeDefined();
  await editors.named("Description");
  const kept = notice();
  if (kept === null) throw new Error("no notice beside the closed description");
  expect(within(kept).getByText(/Speedruns run again\. Mine\./)).toBeDefined();
  expect(patch).not.toHaveBeenCalled();
  await user.click(within(kept).getByRole("button", { name: "Use my text" }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.[1]).toEqual({
    description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again. Mine.\n",
    expected: { description: "Written elsewhere." },
  });
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Description" })).toBeNull());
});

test("a title the reader empties writes nothing, and left, shows the title again", async () => {
  const user = userEvent.setup();
  const { description, patch } = page();
  const title = await openTitle(user);
  await user.clear(title);
  await user.tab();
  expect(titleHeading().textContent).toBe("Rocq and Lean speed work restarted");
  expect(patch).not.toHaveBeenCalled();
  await description();
});

test("the title holds no more than an issue title may, so no longer title is sent", async () => {
  const user = userEvent.setup();
  const { description, patch } = page();
  const title = await openTitle(user);
  expect(title.maxLength).toBe(ISSUE_TITLE_MAX);
  await user.clear(title);
  await user.paste("t".repeat(ISSUE_TITLE_MAX + 1));
  await user.tab();
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.[1]).toEqual({
    expected: { title: "Rocq and Lean speed work restarted" },
    title: "t".repeat(ISSUE_TITLE_MAX),
  });
  await description();
});

test("the title's notice stands outside the heading, which is named by the title alone, and the field names the notice", async () => {
  const user = userEvent.setup({ delay: null });
  const { patch, writtenElsewhere } = await pageWithDescriptionEditor();
  const title = await openTitle(user);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
    writtenElsewhere({ title: "Written elsewhere" });
  });
  const notice = screen.getByRole("alert", { name: "Title, changed by another person" });
  expect(within(notice).getByText("Rocq and Lean speed work restarted, mine")).toBeDefined();
  expect(title.value).toBe("Written elsewhere");
  expect(patch).not.toHaveBeenCalled();
  const heading = screen.getByRole("heading", { level: 1, name: "Written elsewhere" });
  expect(heading.contains(title)).toBe(true);
  expect(heading.contains(notice)).toBe(false);
  expect(notice.id).not.toBe("");
  expect(title.getAttribute("aria-describedby")).toBe(notice.id);
  await user.tab();
  expect(screen.queryByRole("textbox", { name: "Title" })).toBeNull();
  expect(heading.getAttribute("aria-describedby")).toBe(notice.id);
  expect(patch).not.toHaveBeenCalled();
});

test("a reader who may not write reads the description in the same editor, read-only", async () => {
  const { description, patch } = page("rocq-lean", [], false);
  const { box } = await description();
  expect(within(box).getByText("Speedruns run again.")).toBeDefined();
  expect(box.getAttribute("contenteditable")).toBe("false");
  expect(box.getAttribute("aria-readonly")).toBe("true");
  expect(patch).not.toHaveBeenCalled();
});

test("a reader who may not write reads the owner, or that there is none, as text and no button", async () => {
  const { description, writtenElsewhere } = page("rocq-lean", [], false);
  await description();
  const owner = screen.getByText("BET and LINUX controllers");
  expect(owner.parentElement?.textContent).toBe("Owner BET and LINUX controllers");
  expect(owner.closest("button")).toBeNull();
  writtenElsewhere({ owner: "" });
  expect(screen.getByText("No owner").closest("button")).toBeNull();
  expect(screen.queryByRole("combobox", { name: "Owner" })).toBeNull();
});

test("the owner is a chip beside the title, which opens into its field and writes the owner", async () => {
  const user = userEvent.setup({ delay: null });
  const { patch } = await pageWithDescriptionEditor();
  await user.click(await screen.findByRole("button", { name: "Owner BET and LINUX controllers" }));
  const owner = screen.getByRole("combobox", { name: "Owner" });
  expect(document.activeElement).toBe(owner);
  await onFakeClock(async () => {
    await user.clear(owner);
    await user.type(owner, "LINUX controller");
  });
  await user.tab();
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.[1]).toEqual({ owner: "LINUX controller" });
  expect(screen.queryByRole("combobox", { name: "Owner" })).toBeNull();
  expect(screen.getByRole("button", { name: "Owner LINUX controller" })).toBeDefined();
});

test("Owner keeps the focus, and the page, when the read after it gets no answer", async () => {
  const user = userEvent.setup({ delay: null });
  restores.push(emulateChromiumFocusFixup());
  const { description, patch, priorities } = page();
  const chip = await screen.findByRole("button", { name: "Owner BET and LINUX controllers" });
  await description();
  priorities.mockRejectedValue(noAnswer());
  act(() => chip.focus());
  await user.keyboard("{Enter}");
  const owner = screen.getByRole("combobox", { name: "Owner" });
  await onFakeClock(async () => {
    await user.clear(owner);
    await user.type(owner, "LINUX controller");
  });
  await user.keyboard("{Enter}");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  await screen.findByText("Could not refresh this priority. Showing what was last loaded.");
  await afterFrameAndTasks();
  const name = "Owner LINUX controller";
  expectKept("this priority", screen.getByRole("button", { name }), name);
});

test("the title hands the focus to the error's place when Dispatch refuses the read after its save", async () => {
  const user = userEvent.setup({ delay: null });
  restores.push(emulateChromiumFocusFixup());
  const { description, patch, priorities } = page(
    "rocq-lean",
    [],
    true,
    "",
    undefined,
    undefined,
    true
  );
  const heading = await waitFor(titleHeading);
  await description();
  priorities.mockRejectedValue(refusal());
  act(() => heading.focus());
  await user.keyboard(" and quickly{Enter}");
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  await screen.findByText("Could not load the priority.");
  await afterFrameAndTasks();
  expectReplaced("Could not load the priority.");
});

const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });

interface PriorityPress {
  readonly editor: Awaited<ReturnType<ReturnType<typeof page>["description"]>>;
  readonly user: UserEvent;
  readonly view: ReturnType<typeof page>;
}

async function typeOwner(user: UserEvent, text: string): Promise<void> {
  const chip = screen.getByRole("button", { name: "Owner BET and LINUX controllers" });
  act(() => chip.focus());
  await user.keyboard("{Enter}");
  const owner = screen.getByRole("combobox", { name: "Owner" });
  await user.clear(owner);
  await user.keyboard(text);
}

async function toUseMyText(user: UserEvent, notice: string): Promise<() => Promise<void>> {
  const kept = await screen.findByRole("alert", { name: `${notice}, changed by another person` });
  const use = within(kept).getByRole("button", { name: "Use my text" });
  act(() => use.focus());
  return () => user.keyboard("{Enter}");
}

const PRIORITY_PRESSES = {
  "Enter in Owner": async ({ user }: PriorityPress) => {
    await onFakeClock(() => typeOwner(user, "LINUX controller"));
    return () => user.keyboard("{Enter}");
  },
  "Owner, its typing at rest,":
    async ({ user }: PriorityPress) =>
    () =>
      typeOwner(user, "LINUX controller"),
  "Use my text over Owner": async ({ user, view }: PriorityPress) => {
    await onFakeClock(async () => {
      await typeOwner(user, "LINUX controller");
      view.writtenElsewhere({ owner: "Another controller" });
    });
    return toUseMyText(user, "Owner");
  },
  "the title, its typing at rest,":
    async ({ user }: PriorityPress) =>
    async () => {
      act(() => titleHeading().focus());
      await user.keyboard(" and quickly");
    },
  "the description, its typing at rest,":
    async ({ editor }: PriorityPress) =>
    async () => {
      act(() => {
        editor.handle.view.focus();
        writeAtEnd(editor.handle, " And quickly.");
      });
    },
  "Use my text over the description": async ({ editor, user, view }: PriorityPress) => {
    act(() => {
      editor.handle.view.focus();
      writeAtEnd(editor.handle, " Mine.");
    });
    view.writtenElsewhere({ description: "Written elsewhere." });
    return toUseMyText(user, "Description");
  },
} as const;

test.each([
  ["Enter in Owner", 403, "saved now"],
  ["Enter in Owner", 404, "saved before"],
  ["Owner, its typing at rest,", 403, "saved now"],
  ["Use my text over Owner", 404, "saved now"],
  ["the title, its typing at rest,", 403, "saved now"],
  ["the description, its typing at rest,", 403, "saved now"],
  ["the description, its typing at rest,", 404, "saved before"],
  ["Use my text over the description", 403, "saved now"],
] as const)(
  "%s hands the focus to the error's place when Dispatch answers the read after it with %i, its write %s",
  async (name, status, answer) => {
    await refuseReadAfter(name, { answer, status });
    expectReplaced("Could not load the priority.");
  }
);

const TYPING_ON = {
  "Owner, its typing at rest,": ({ user }: PriorityPress) => user.keyboard("s"),
  "the description, its typing at rest,": async ({ editor }: PriorityPress) => {
    act(() => writeAtEnd(editor.handle, " More."));
    fireEvent.input(editor.handle.view.dom);
  },
  "the title, its typing at rest,": ({ user }: PriorityPress) => user.keyboard("s"),
} as const;

test.each(Object.keys(TYPING_ON) as (keyof typeof TYPING_ON)[])(
  "%s saved, hands no focus on when Dispatch refuses the read after it while the reader types on",
  async (name) => {
    await refuseReadAfter(name, { typesOn: TYPING_ON[name] });
    expect(document.activeElement).toBe(document.body);
  }
);

test("the title, saved again at the next rest while its first press lasts, hands the focus to the error's place when Dispatch refuses the read after it", async () => {
  await refuseReadAfter("the title, its typing at rest,", {
    goesOn: async ({ user, view }) => {
      const saves = view.patch.mock.calls.length;
      await user.keyboard("s");
      await waitFor(() => expect(view.patch.mock.calls.length).toBeGreaterThan(saves));
      await afterFrameAndTasks();
    },
  });
  expectReplaced("Could not load the priority.");
});

test("the title, emptied after its save, which saves nothing at the pause, hands no focus on when Dispatch refuses the read after that save", async () => {
  await refuseReadAfter("the title, its typing at rest,", {
    goesOn: async ({ user, view }) => {
      const saves = view.patch.mock.calls.length;
      await user.clear(document.activeElement as HTMLTextAreaElement);
      await act(() => new Promise((rested) => setTimeout(rested, SAVE_AFTER_MS + 100)));
      expect(view.patch).toHaveBeenCalledTimes(saves);
    },
  });
  expect(document.activeElement).toBe(document.body);
});

async function refuseReadAfter(
  name: keyof typeof PRIORITY_PRESSES,
  {
    answer = "saved now",
    goesOn,
    status = 403,
    typesOn,
  }: {
    readonly answer?: "saved now" | "saved before";
    readonly goesOn?: (page: PriorityPress) => Promise<void>;
    readonly status?: number;
    readonly typesOn?: (page: PriorityPress) => Promise<void>;
  }
): Promise<void> {
  const user = userEvent.setup({ delay: null });
  restores.push(emulateChromiumFocusFixup());
  const view = page("rocq-lean", [], true, "", undefined, appQueryClient, true);
  const written = Promise.withResolvers<Priority>();
  view.patch.mockReturnValue(written.promise);
  await waitFor(titleHeading);
  const editor = await view.description();
  const press = await PRIORITY_PRESSES[name]({ editor, user, view });
  const read = Promise.withResolvers<PrioritiesV2>();
  view.priorities.mockClear();
  view.priorities.mockReturnValue(read.promise);
  await press();
  await waitFor(() => expect(view.patch).toHaveBeenCalledTimes(1));
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  await act(async () => {
    if (answer === "saved before") written.reject(savedBefore);
    else written.resolve(saved("rocq-lean"));
  });
  await waitFor(() => expect(view.priorities).toHaveBeenCalled());
  await afterFrameAndTasks();
  await afterFrameAndTasks();
  expect(document.activeElement).not.toBe(document.body);
  await goesOn?.({ editor, user, view });
  await act(async () => read.reject(new ApiError(status, { error: "not yours" })));
  while (typesOn !== undefined && screen.queryByText("Could not load the priority.") === null) {
    await typesOn({ editor, user, view });
    await afterFrameAndTasks();
  }
  await screen.findByText("Could not load the priority.");
  await afterFrameAndTasks();
  expect(screen.queryByRole("button", { name: "Retry" })).toBeNull();
}

test("a change made while an earlier change to the priority is out waits for it", async () => {
  const user = userEvent.setup({ delay: null });
  const { client, patch } = await pageWithDescriptionEditor();
  const first = Promise.withResolvers<Priority>();
  patch.mockImplementationOnce(() => first.promise);
  await user.click(await screen.findByRole("button", { name: "Owner BET and LINUX controllers" }));
  const owner = screen.getByRole("combobox", { name: "Owner" });
  await onFakeClock(async () => {
    await user.clear(owner);
    await user.type(owner, "LINUX controller");
  });
  await user.tab();
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  const title = await openTitle(user);
  await onFakeClock(async () => {
    await user.type(title, " again");
  });
  await user.tab();
  await waitFor(() =>
    expect(writesOf(client).rows()).toContainEqual(
      expect.objectContaining({
        detail: expect.objectContaining({ text: "Rocq and Lean speed work restarted again" }),
        sent: false,
        status: "queued",
      })
    )
  );
  expect(patch).toHaveBeenCalledTimes(1);
  await act(async () => first.resolve(saved("rocq-lean")));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(patch.mock.calls[1]?.[1]).toEqual({
    expected: { title: "Rocq and Lean speed work restarted" },
    title: "Rocq and Lean speed work restarted again",
  });
});

test("one link out leaves the scope, naming the issues and why", async () => {
  const { description } = page("rocq-lean", [
    issue("CORE-1", ["rocq-lean"]),
    issue("CORE-4", ["rocq-lean"]),
  ]);
  const out = await screen.findByRole("link", { name: "Open in CORE" });
  expect(out.getAttribute("href")).toBe(
    "/projects/CORE/issues?only=CORE-1%2CCORE-4&onlyLabel=Rocq+and+Lean+speed+work+restarted&nofilter=1"
  );
  await description();
});

test("the work under the priority is the issues table, scoped, under its own prefix, drawing its first page while its whole read is out", async () => {
  const { description, listing, pages } = page(
    "rocq-lean",
    [issue("CORE-1", ["rocq-lean"]), issue("OPS-2")],
    true,
    "",
    undefined,
    appQueryClient
  );
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  expect(await within(work).findByRole("row", { name: "CORE-1 Work CORE-1" })).toBeDefined();
  expect(within(work).queryByRole("row", { name: "OPS-2 Work OPS-2" })).toBeNull();
  expect(pageRequests(pages)).toEqual({
    first: [{ advances: ["rocq-lean"], open: true, limit: 200, offset: 0 }],
    whole: [{ advances: ["rocq-lean"], open: true, limit: 250, offset: 0 }],
  });
  expect(listing.mock.calls.filter(([options]) => options?.advances !== undefined)).toEqual([]);
  await description();
});

test.each([
  {
    name: "the next day",
    at: "2026-10-04T17:00:00Z",
    next: "2026-10-05T17:00:00Z",
    zone: "America/Los_Angeles",
    before: "Today",
    after: "Yesterday",
  },
  {
    name: "another zone on the same calendar day",
    at: "2026-10-04T03:00:00Z",
    next: "2026-10-04T17:00:00Z",
    zone: "Europe/London",
    before: "Yesterday",
    after: "Today",
  },
])(
  "a work-list change updates history headings on $name",
  async ({ at, next, zone, before, after }) => {
    const previousZone = process.env.TZ;
    process.env.TZ = "America/Los_Angeles";
    setSystemTime(new Date("2026-10-04T17:00:00Z"));
    try {
      const { client, description } = page("rocq-lean", [issue("CORE-1", ["rocq-lean"])]);
      await description();
      const history = priorityHistoryQuery("rocq-lean").queryKey;
      await waitFor(() => expect(client.getQueryData<PriorityAct[]>(history)).toEqual([]));
      await act(async () => {
        client.setQueryData(history, [
          {
            actor: { id: "alice", kind: "user" },
            asserted: true,
            at,
            field: "title",
            issue: "",
            value: "A history act",
          },
        ]);
      });
      const margin = screen.getByRole("complementary", { name: "Margin" });
      expect(within(margin).getByText(before, { exact: true })).toBeVisible();

      process.env.TZ = zone;
      setSystemTime(new Date(next));
      await act(async () => {
        client.setQueryData(advancesIssuesQuery({ advances: "rocq-lean" }, true).queryKey, [
          issue("CORE-1", ["rocq-lean"]),
          issue("CORE-2", ["rocq-lean"]),
        ]);
      });

      await screen.findByRole("row", { name: "CORE-2 Work CORE-2" });
      expect(within(margin).getByText(after, { exact: true })).toBeVisible();
      expect(within(margin).queryByText(before, { exact: true })).toBeNull();
    } finally {
      setSystemTime();
      if (previousZone === undefined) delete process.env.TZ;
      else process.env.TZ = previousZone;
    }
  }
);

const manyIssues = (count: number) =>
  Array.from({ length: count }, (_, index) => issue(`CORE-${index + 1}`, ["rocq-lean"]));

const drawnKeys = (work: HTMLElement) =>
  [...work.querySelectorAll("[data-issue-row]")].map((row) => row.getAttribute("data-issue-row"));

const drawnNumbers = (work: HTMLElement) =>
  drawnKeys(work).map((key) => Number(key?.slice("CORE-".length)));

function heldWhole(): { gate: () => Promise<void>; release: () => void } {
  const held = Promise.withResolvers<void>();
  restores.push(() => held.resolve());
  return { gate: () => held.promise, release: () => held.resolve() };
}

test("the work's first page draws at once in the server's order, and the rest loads behind it", async () => {
  const { gate, release } = heldWhole();
  const { description, pages } = page("rocq-lean", manyIssues(450), true, "", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0), { timeout: 5000 });
  const firstPage = drawnNumbers(work);
  expect(firstPage).toEqual(firstPage.map((_, index) => (firstPage[0] ?? 0) + index));
  expect(Math.max(...firstPage)).toBeLessThanOrEqual(200);
  expect(within(work).getByText(/Loading the rest of the issues… 200 of 450 in\./)).toBeDefined();
  expect(screen.queryByRole("link", { name: "Open in CORE" })).toBeNull();
  expect(pageRequests(pages).first.map(({ offset }) => offset)).toEqual([0]);
  expect(pageRequests(pages).whole.map(({ offset }) => offset)).toEqual([0]);
  await act(async () => release());
  await waitFor(() => expect(within(work).queryByText(/Loading the rest/)).toBeNull());
  expect(await screen.findByRole("link", { name: "Open in CORE" })).toBeDefined();
  expect(pageRequests(pages).first.map(({ offset }) => offset)).toEqual([0]);
  expect(pageRequests(pages).whole.map(({ offset }) => offset)).toEqual([0, 249]);
  await description();
});

const linksLine = (work: HTMLElement) => within(work).getByTestId("priority-work-links");

test("the links out of the scope land in the line the page drew while the work's whole read was out", async () => {
  const { gate, release } = heldWhole();
  const { description } = page("rocq-lean", manyIssues(450), true, "", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  const line = linksLine(work);
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0), { timeout: 5000 });
  expect(within(work).getByText(/Loading the rest of the issues… 200 of 450 in\./)).toBeDefined();
  expect(line.textContent).toBe("");
  expect(line.className).toContain("h-5");
  expect(line.className).toContain("touch-floor:h-11");
  await act(async () => release());
  const out = await within(line).findByRole("link", { name: "Open in CORE" });
  expect(linksLine(work)).toBe(line);
  expect(out.getAttribute("title")).toBe("Open in CORE");
  await description();
});

test("a priority no open issue advances says so in the line of links out", async () => {
  const { description } = page("rocq-lean", [issue("OPS-2")]);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await waitFor(() =>
    expect(linksLine(work).textContent).toBe("No open issue advances this priority.")
  );
  expect(within(linksLine(work)).queryAllByRole("link")).toHaveLength(0);
  await description();
});

test("a whole read of the work that fails ends the notice of the rest, and Retry reads it again", async () => {
  const user = userEvent.setup();
  let reads = 0;
  const gate = async ({ offset }: { readonly offset: number }) => {
    if (offset > 0) return;
    reads += 1;
    if (reads <= 1) throw new ApiError(500, { error: "Dispatch could not read it" });
  };
  const { description } = page("rocq-lean", manyIssues(450), true, "", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0));
  expect((await within(work).findByRole("alert")).textContent).toContain("Could not load issues.");
  expect(reads).toBe(1);
  expect(within(work).queryByText(/Loading the rest of the issues/)).toBeNull();
  expect(within(work).queryByRole("group", { name: "Issues by status" })).toBeNull();
  expect(within(work).getByTestId("issues-table-pager").textContent).not.toMatch(/\bof\b/);
  await user.click(within(work).getByRole("button", { name: "Retry loading issues" }));
  await waitFor(() => expect(within(work).queryByRole("alert")).toBeNull());
  expect(reads).toBe(2);
  expect(within(work).queryByText(/Loading the rest/)).toBeNull();
  expect(await screen.findByRole("link", { name: "Open in CORE" })).toBeDefined();
  expect(within(work).getByRole("group", { name: "Issues by status" })).toBeDefined();
  await description();
});

test("a list of the work that Dispatch refuses to read again takes its keys out of the links above it, and a read that succeeds brings them back", async () => {
  let refused = false;
  const gate = async () => {
    if (refused) throw refusal();
  };
  const { client, description } = page(
    "rocq-lean",
    manyIssues(450),
    true,
    "",
    gate,
    appQueryClient
  );
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  const line = linksLine(work);
  await within(line).findByRole("link", { name: "Open in CORE" });
  refused = true;
  const readAgain = () =>
    act(() =>
      client.refetchQueries({
        queryKey: advancesIssuesQuery({ advances: "rocq-lean" }, true).queryKey,
      })
    );
  await readAgain();
  expect((await within(work).findByRole("alert")).textContent).toContain("Could not load issues.");
  expect(within(line).queryAllByRole("link")).toHaveLength(0);
  refused = false;
  expect(within(work).queryByRole("button", { name: "Retry loading issues" })).toBeNull();
  await readAgain();
  expect(await within(line).findByRole("link", { name: "Open in CORE" })).toBeDefined();
  await description();
});

test("a first page of the work that Dispatch refuses while the whole list is unread takes its rows and its links away, and the whole list brings them back", async () => {
  const user = userEvent.setup();
  let answers = false;
  const gate = async () => {
    if (!answers) throw noAnswer();
  };
  const { client, description, pages } = page(
    "rocq-lean",
    manyIssues(150),
    true,
    "",
    gate,
    appQueryClient
  );
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  const line = linksLine(work);
  await within(line).findByRole("link", { name: "Open in CORE" });
  await waitFor(() => expect(drawnKeys(work)).not.toEqual([]));

  const served = pages.getMockImplementation();
  pages.mockImplementation(async (options) => {
    if (served === undefined || !readsWhole(options)) throw refusal();
    return served(options);
  });
  await act(() =>
    client.refetchQueries({
      exact: true,
      queryKey: listingFirstPageQuery({ advances: "rocq-lean" }, true).queryKey,
    })
  );
  expect(drawnKeys(work)).toEqual([]);
  expect(within(line).queryAllByRole("link")).toHaveLength(0);
  expect((await within(work).findByRole("alert")).textContent).toContain("Could not load issues.");

  answers = true;
  await user.click(within(work).getByRole("button", { name: "Retry loading issues" }));
  expect(await within(line).findByRole("link", { name: "Open in CORE" })).toBeDefined();
  expect(drawnKeys(work)).not.toEqual([]);
  await description();
});

const statusCounts = (work: HTMLElement) =>
  within(within(work).getByRole("group", { name: "Issues by status" }))
    .getAllByRole("button")
    .map((segment) => segment.getAttribute("title"));

test("while the work's whole read is out, nothing counts its rows, and once it is in each counts every issue", async () => {
  const user = userEvent.setup();
  const { gate, release } = heldWhole();
  const { description } = page("rocq-lean", manyIssues(450), true, "", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0), { timeout: 5000 });
  expect(within(work).getByText(/Loading the rest of the issues… 200 of 450 in\./)).toBeDefined();
  expect(within(work).queryByRole("group", { name: "Issues by status" })).toBeNull();
  const pager = within(work).getByTestId("issues-table-pager");
  expect(within(pager).getByText("Page 1")).toBeDefined();
  expect(pager.textContent).not.toMatch(/\bof\b/);
  const key = drawnKeys(work)[0] ?? "";
  const row = work.querySelector(`[data-issue-row="${key}"]`) as HTMLElement;
  await user.click(within(row).getByRole("checkbox", { name: `Select ${key}` }));
  expect(screen.queryByRole("button", { name: /^Select all \d+ matching$/ })).toBeNull();

  await act(async () => release());
  await waitFor(() => expect(within(work).queryByText(/Loading the rest/)).toBeNull());
  expect(statusCounts(work)).toEqual(["In progress: 450"]);
  expect(within(pager).getByText("Page 1 of 9")).toBeDefined();
  expect(within(pager).getByText("450 of 450 issues")).toBeDefined();
  expect(screen.getByRole("button", { name: "Select all 450 matching" })).toBeDefined();
  await description();
});

test("a link to a page of the work past the rows in waits for the whole read, then draws the last page", async () => {
  const { gate, release } = heldWhole();
  const { description } = page("rocq-lean", manyIssues(450), true, "?w.page=10", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  expect(await within(work).findByText("Page 10 shows once every issue is in.")).toBeDefined();
  expect(drawnKeys(work)).toEqual([]);
  const pager = within(work).getByTestId("issues-table-pager");
  expect(within(pager).getByText("Page 10")).toBeDefined();
  await act(async () => release());
  await waitFor(() => expect(within(pager).getByText("Page 9 of 9")).toBeDefined());
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0), { timeout: 5000 });
  expect(Math.min(...drawnNumbers(work))).toBeGreaterThan(400);
  await description();
});

test("a sort of the work waits for the whole read, then applies to every issue", async () => {
  const { gate, release } = heldWhole();
  const { description } = page("rocq-lean", manyIssues(450), true, "?w.sort=-key", gate);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  expect(
    await within(work).findByText("Filters and sorts apply once every issue is in.")
  ).toBeDefined();
  expect(drawnKeys(work)).toEqual([]);
  expect(
    within(work)
      .getByRole("button", { name: /^Key\b/ })
      .getAttribute("title")
  ).toContain("Sort by Key once every issue is in");
  expect(
    within(work).getByRole("button", { name: /^Filter Status once every issue is in/ })
  ).toBeDefined();
  await act(async () => release());
  await waitFor(() => expect(drawnNumbers(work).length).toBeGreaterThan(0), { timeout: 5000 });
  const drawn = drawnNumbers(work);
  expect(drawn).toEqual(drawn.map((_, index) => (drawn[0] ?? 0) - index));
  expect(Math.min(...drawn)).toBeGreaterThan(200);
  expect(within(work).queryByText("Filters and sorts apply once every issue is in.")).toBeNull();
  await description();
});

test("a priority picked on the work table shows on its row at once, and stays until a read after the save answers", async () => {
  const user = userEvent.setup();
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  restores.push(() => patchIssue.mockRestore());
  const rows = [issue("CORE-1", ["rocq-lean"])];
  const { client, description, pages } = page("rocq-lean", rows);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await within(work).findByRole("row", { name: "CORE-1 Work CORE-1" });
  await user.click(within(work).getByRole("button", { name: "Columns" }));
  await user.click(
    within(screen.getByRole("dialog", { name: "Columns" })).getByRole("checkbox", {
      name: "Priority",
    })
  );
  await user.keyboard("{Escape}");
  const trigger = () => within(work).getByRole("button", { name: pickNamed("Priority of CORE-1") });
  const cached = () =>
    client.getQueryData(advancesIssuesQuery({ advances: "rocq-lean" }, true).queryKey)?.[0]
      ?.priority;
  await pickIn(user, trigger, "P2");
  expect(cached()).toBe(2);
  await afterFrameAndTasks();
  expect(shownBy(trigger())).toBe("P2");
  const sent = pageRequests(pages).whole.length;
  await act(() => client.refetchQueries({ queryKey: ["issues", "advances"] }));
  expect(pageRequests(pages).whole.length).toBeGreaterThan(sent);
  expect(cached()).toBe(2);
  expect(shownBy(trigger())).toBe("P2");
  rows.splice(0, 1, { ...issue("CORE-1", ["rocq-lean"]), priority: 2, resolved_priority: 2 });
  await act(async () => {
    save.resolve({ ...pickedIssue, priority: 2 });
    await save.promise;
  });
  await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
  await act(() => client.refetchQueries({ queryKey: ["issues", "advances"] }));
  expect(shownBy(trigger())).toBe("P2");
  await description();
});

test("the work table opens with the issue, its title, its status and its project", async () => {
  const user = userEvent.setup();
  const { description } = page("rocq-lean", [issue("CORE-1", ["rocq-lean"])]);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  await within(work).findByRole("row", { name: "CORE-1 Work CORE-1" });
  await user.click(within(work).getByRole("button", { name: "Columns" }));
  const menu = screen.getByRole("dialog", { name: "Columns" });
  for (const name of ["Key", "Title", "Status", "Project"])
    expect(within(menu).getByRole("checkbox", { name })).toBeChecked();
  for (const name of ["Claimed by", "Updated", "Priority", "Queue", "Assignee"])
    expect(within(menu).getByRole("checkbox", { name })).not.toBeChecked();
  await user.keyboard("{Escape}");
  await description();
});

test("j, k, x and Enter act on the work rows, the one table the page draws", async () => {
  const user = userEvent.setup();
  const { description } = page("rocq-lean", [
    issue("CORE-1", ["rocq-lean"]),
    issue("CORE-4", ["rocq-lean"]),
  ]);
  const work = await screen.findByRole("region", { name: "Work advancing this priority" });
  const first = await within(work).findByRole("row", { name: "CORE-1 Work CORE-1" });
  await within(work).findByRole("row", { name: "CORE-4 Work CORE-4" });
  await description();
  const focused = () => document.activeElement?.getAttribute("data-issue-row");
  first.focus();
  await user.keyboard("j");
  expect(focused()).toBe("CORE-4");
  await user.keyboard("k");
  expect(focused()).toBe("CORE-1");
  await user.keyboard("x");
  await waitFor(() =>
    expect(within(work).getByRole("checkbox", { name: "Select CORE-1" })).toBeChecked()
  );
  expect(within(work).getByRole("checkbox", { name: "Select CORE-4" })).not.toBeChecked();
  await user.keyboard("{Enter}");
  expect((await screen.findByTestId("landed")).textContent).toBe("/issues/CORE-1");
});

test("an id no priority carries says so and gives the way back", async () => {
  page("not-written");
  expect(await screen.findByText("No priority of that id is written.")).toBeDefined();
  expect(screen.getByRole("link", { name: "‹ Priorities" })).toBeDefined();
});

function keepRefusedTitle(id: string, text: string, over: string) {
  const key = `refused-rename-${id}`;
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "PATCH",
      detail: { attribute: "title", expected: over, id, text },
      key,
      kind: "priority-text",
      label: `Rename the priority “${over}” to “${text}”`,
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request: priorityPatchRequest(id, { expected: { title: over }, title: text }),
      sent: true,
      state: {
        refusal: {
          code: "PRIORITY_CHANGED",
          kind: "api",
          message: PRIORITY_TITLE_CHANGED.message,
          status: 409,
        },
        status: "refused",
      },
      target: `priority:${id}`,
      version: 1,
    })
  );
}

// If this test fails because it is brittle, delete it.
test.each([
  ["whose read Dispatch refused", "rocq-lean", "Could not load the priority."],
  ["of an id no priority carries", "not-written", "No priority of that id is written."],
] as const)(
  "a priority's page %s leaves a refused title on the shell's line",
  async (_how, id, says) => {
    const { description, priorities, reload } = page(id);
    await screen.findByRole("link", { name: "‹ Priorities" });
    if (id === "rocq-lean") await description();
    const mine = "Their title, mine";
    keepRefusedTitle(id, mine, "Their title");
    if (id === "rocq-lean")
      priorities.mockRejectedValue(new ApiError(500, { error: "Dispatch could not read it" }));
    const client = await reload({ waitForDescription: false });
    expect(await screen.findByText(says)).toBeDefined();
    expect(writesOf(client).rows()).toMatchObject([
      { claimed: false, detail: { id, text: mine }, status: "refused" },
    ]);
    const line = await screen.findByTestId("pending-writes");
    expect(within(line).getByRole("note", { name: "Your text:" }).textContent).toBe(mine);
    expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  }
);

// If this test fails because it is brittle, delete it.
test("a description a reload took up and another person's change refused is kept beside the description, closed or not", async () => {
  const user = userEvent.setup();
  const { client, description, patch } = page();
  await description();
  await user.click(screen.getByRole("button", { name: "Description" }));
  await waitFor(() => expect(screen.queryByRole("textbox", { name: "Description" })).toBeNull());
  const mine = "Speedruns run again, every night.\n\nMine.";
  const body = { description: mine, expected: { description: "Speedruns run." } };
  const request = priorityPatchRequest("rocq-lean", body);
  const key = "resumed-description";
  sessionStorage.setItem(
    `dispatch.write:${key}`,
    JSON.stringify({
      carried: "PATCH",
      detail: { attribute: "description", expected: "Speedruns run.", id: "rocq-lean", text: mine },
      key,
      kind: "priority-text",
      label: "Description of the priority “Rocq and Lean speed work restarted”",
      login: "alice",
      presentation: "indicator",
      pressedAt: Date.now(),
      request,
      sent: true,
      state: { status: "sending" },
      target: "priority:rocq-lean",
      version: 1,
    })
  );
  patch.mockRejectedValueOnce(PRIORITY_DESCRIPTION_CHANGED);
  act(() => writesOf(client).resume("alice"));
  const notice = await screen.findByRole("alert", {
    name: "Description, changed by another person",
  });
  expect(within(notice).getByText(/Speedruns run again, every night\./)).toBeDefined();
  expect(within(notice).getByRole("button", { name: "Use my text" })).toBeDefined();
  expect(writesOf(client).rows()).toMatchObject([{ claimed: true, status: "refused" }]);
  expect(screen.queryByTestId("pending-writes")).toBeNull();
  expect(patch).toHaveBeenCalledTimes(1);
  expect(patch.mock.calls[0]?.[1]).toEqual(body);
  await description();
});

async function refusedTitle(
  priorities: { mockResolvedValue: (body: PrioritiesV2) => unknown },
  patch: { mockRejectedValueOnce: (refusal: Error) => unknown }
) {
  const user = userEvent.setup({ delay: null });
  const title = await openTitle(user);
  priorities.mockResolvedValue(writtenOver("rocq-lean", { title: "Theirs" }));
  patch.mockRejectedValueOnce(PRIORITY_TITLE_CHANGED);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
  });
  await user.tab();
  const notice = await screen.findByRole("alert", { name: "Title, changed by another person" });
  expect(within(notice).getByText(`${ROWS[1]?.title}, mine`)).toBeDefined();
  expect(titleHeading().textContent).toBe("Theirs");
  return { notice, user };
}

async function keptTitle(writtenElsewhere: (overrides: Partial<PriorityRow>) => void) {
  const user = userEvent.setup({ delay: null });
  const title = await openTitle(user);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
    writtenElsewhere({ title: "Theirs" });
  });
  const notice = await screen.findByRole("alert", { name: "Title, changed by another person" });
  expect(within(notice).getByText(`${ROWS[1]?.title}, mine`)).toBeDefined();
  expect(title).toHaveValue("Theirs");
  return { notice, user };
}

async function titleBesideTheirs(sent: boolean) {
  const drawn = await pageWithDescriptionEditor();
  const { notice, user } = sent
    ? await refusedTitle(drawn.priorities, drawn.patch)
    : await keptTitle(drawn.writtenElsewhere);
  return { ...drawn, notice, user };
}

const titleFlows = [
  ["another person's change refused", { over: ROWS[1]?.title, sent: true }],
  ["the field kept as another person's arrived", { over: "Theirs", sent: false }],
] as const;

test.each(titleFlows)(
  "a title %s outlives leaving the page, is offered again on the way back, and using it lets it go",
  async (_flow, { over, sent }) => {
    const { backToPriority, client, patch, user } = await titleBesideTheirs(sent);
    const mine = `${ROWS[1]?.title}, mine`;
    const sentBefore = sent ? 1 : 0;
    expect(patch).toHaveBeenCalledTimes(sentBefore);
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(writesOf(client).rows()).toMatchObject([
      {
        claimed: true,
        detail: { attribute: "title", expected: over, text: mine },
        sent,
        status: "refused",
      },
    ]);

    await user.click(screen.getByRole("link", { name: "‹ Priorities" }));
    const line = await screen.findByTestId("pending-writes");
    expect(
      within(line).getByText(
        `Not saved because another person changed it: Rename the priority “${over}” to “${mine}”`
      )
    ).toBeDefined();
    expect(within(line).getByRole("note", { name: "Your text:" }).textContent).toBe(mine);
    expect(within(line).queryByRole("button", { name: "Retry" })).toBeNull();

    await backToPriority(user);
    const notice = await screen.findByRole("alert", { name: "Title, changed by another person" });
    expect(within(notice).getByText(mine)).toBeDefined();
    expect(screen.queryByTestId("pending-writes")).toBeNull();
    expect(patch).toHaveBeenCalledTimes(sentBefore);

    await user.click(within(notice).getByRole("button", { name: "Use my text" }));
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(sentBefore + 1));
    expect(patch.mock.calls[sentBefore]?.slice(0, 2)).toEqual([
      "rocq-lean",
      { expected: { title: "Theirs" }, title: mine },
    ]);
    await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
    expect(keptWrites()).toEqual([]);
  }
);

test.each(titleFlows)(
  "a title %s outlives a reload, and keeping theirs lets it go",
  async (_flow, { sent }) => {
    const { patch, reload } = await titleBesideTheirs(sent);
    expect(keptWrites()).toHaveLength(1);
    const client = await reload();
    const notice = await screen.findByRole("alert", { name: "Title, changed by another person" });
    expect(within(notice).getByText(`${ROWS[1]?.title}, mine`)).toBeDefined();
    expect(writesOf(client).rows()).toMatchObject([{ claimed: true, status: "refused" }]);
    expect(screen.queryByTestId("pending-writes")).toBeNull();

    await userEvent.setup().click(within(notice).getByRole("button", { name: "Keep their text" }));
    expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
    expect(writesOf(client).rows()).toEqual([]);
    expect(keptWrites()).toEqual([]);
    expect(titleHeading().textContent).toBe("Theirs");
    expect(patch).toHaveBeenCalledTimes(sent ? 1 : 0);
  }
);

test("a title another person's change refused goes once the page reads it, so leaving shows nothing", async () => {
  const { client, patch, priorities, writtenElsewhere } = await pageWithDescriptionEditor();
  const { user } = await refusedTitle(priorities, patch);
  writtenElsewhere({ title: `${ROWS[1]?.title}, mine` });
  await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
  expect(keptWrites()).toEqual([]);
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();

  await user.click(screen.getByRole("link", { name: "‹ Priorities" }));
  await screen.findByRole("link", { name: "Back to the priority" });
  expect(screen.queryByTestId("pending-writes")).toBeNull();
  expect(patch).toHaveBeenCalledTimes(1);
});

test("going to another priority's page hands the title another person's change refused back to the line", async () => {
  const { client, description, patch, priorities } = await pageWithDescriptionEditor();
  const { user } = await refusedTitle(priorities, patch);
  await user.click(screen.getByRole("link", { name: "The runbook's page" }));
  await waitFor(() => expect(titleHeading().textContent).toBe("The fleet has a runbook"));
  await description();
  const line = await screen.findByTestId("pending-writes");
  expect(within(line).getByRole("note", { name: "Your text:" }).textContent).toBe(
    `${ROWS[1]?.title}, mine`
  );
  expect(writesOf(client).rows()).toMatchObject([{ claimed: false, status: "refused" }]);
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
});

test("a title typed while a refused one waits for its read is on the shell's line once the page goes", async () => {
  const user = userEvent.setup({ delay: null });
  const { client, description, patch, priorities } = page();
  const title = await openTitle(user);
  await description();
  priorities.mockImplementation(() => Promise.withResolvers<PrioritiesV2>().promise);
  patch.mockRejectedValueOnce(PRIORITY_TITLE_CHANGED);
  const writes = writesOf(client);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
    await user.tab();
    await act(async () => {
      await settle();
    });
    expect(writes.rows()).toMatchObject([{ claimed: true, status: "refused" }]);
    await user.click(titleHeading());
    await user.type(screen.getByRole("textbox", { name: "Title" }), ", more");
    // A click alone, which leaves the focus in the field as it goes with the page.
    fireEvent.click(screen.getByRole("link", { name: "‹ Priorities" }));
  });
  expect(writes.rows()).toMatchObject([
    { claimed: false, detail: { text: `${ROWS[1]?.title}, mine` }, sent: true, status: "refused" },
    {
      claimed: false,
      detail: { text: `${ROWS[1]?.title}, mine, more` },
      sent: false,
      status: "refused",
    },
  ]);
  const line = await screen.findByTestId("pending-writes");
  expect(
    within(line)
      .getAllByRole("note", { name: "Your text:" })
      .map((note) => note.textContent)
  ).toEqual([`${ROWS[1]?.title}, mine`, `${ROWS[1]?.title}, mine, more`]);
  expect(patch).toHaveBeenCalledTimes(1);
});

test("a title written once the page read another person's, before the field took it in, names the title the field started from, and is offered once", async () => {
  const user = userEvent.setup({ delay: null });
  const { beforeEffects, client, patch, writtenElsewhere } = await pageWithDescriptionEditor();
  const title = await openTitle(user);
  patch.mockRejectedValueOnce(PRIORITY_TITLE_CHANGED);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
    beforeEffects(() => jest.advanceTimersByTime(SAVE_AFTER_MS));
    writtenElsewhere({ title: "Theirs" });
    await act(async () => {
      await settle();
    });
  });
  const mine = `${ROWS[1]?.title}, mine`;
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "rocq-lean",
    { expected: { title: ROWS[1]?.title }, title: mine },
  ]);
  await waitFor(() =>
    expect(writesOf(client).rows()).toMatchObject([
      { claimed: true, detail: { text: mine }, sent: true, status: "refused" },
    ])
  );
  const notices = await screen.findAllByRole("alert", { name: "Title, changed by another person" });
  expect(notices).toHaveLength(1);
  expect(within(notices[0] as HTMLElement).getAllByText(mine)).toHaveLength(1);
  expect(title).toHaveValue("Theirs");
  expect(patch).toHaveBeenCalledTimes(1);
});

test("a description written once the page read another person's, before the editor took it in, names the description the editor started from, and is offered once", async () => {
  const { beforeEffects, client, description, patch, writtenElsewhere } = page();
  const { box, handle } = await description();
  handle.view.focus();
  patch.mockRejectedValueOnce(PRIORITY_DESCRIPTION_CHANGED);
  await onFakeClock(async () => {
    writeAtEnd(handle, " Mine.");
    beforeEffects(() => jest.advanceTimersByTime(SAVE_AFTER_MS));
    writtenElsewhere({ description: "Written elsewhere." });
    await act(async () => {
      await settle();
    });
  });
  const mine = "# Rocq and Lean speed work restarted\n\nSpeedruns run again. Mine.\n";
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
  expect(patch.mock.calls[0]?.slice(0, 2)).toEqual([
    "rocq-lean",
    {
      description: mine,
      expected: { description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again." },
    },
  ]);
  await waitFor(() =>
    expect(writesOf(client).rows()).toMatchObject([
      { claimed: true, detail: { text: mine }, sent: true, status: "refused" },
    ])
  );
  const notices = await screen.findAllByRole("alert", {
    name: "Description, changed by another person",
  });
  expect(notices).toHaveLength(1);
  expect(
    within(notices[0] as HTMLElement).getAllByText(/Speedruns run again\. Mine\./)
  ).toHaveLength(1);
  expect(box.textContent).toBe("Written elsewhere.");
  expect(patch).toHaveBeenCalledTimes(1);
});

test("Use my text writes the title the field holds already, over the title it took in, and it lands", async () => {
  const user = userEvent.setup({ delay: null });
  const { client, description, descriptionBuilt, patch } = page();
  await descriptionBuilt();
  const title = await openTitle(user);
  patch.mockRejectedValueOnce(PRIORITY_TITLE_CHANGED);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
  });
  await user.tab();
  const mine = `${ROWS[1]?.title}, mine`;
  const notice = await screen.findByRole("alert", { name: "Title, changed by another person" });
  expect(within(notice).getByText(mine)).toBeDefined();
  expect(titleHeading().textContent).toBe(mine);
  await user.click(within(notice).getByRole("button", { name: "Use my text" }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(patch.mock.calls[1]?.slice(0, 2)).toEqual([
    "rocq-lean",
    { expected: { title: ROWS[1]?.title }, title: mine },
  ]);
  await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  expect(screen.queryByRole("textbox", { name: "Description" })).toBeNull();
  await description();
});

test("Use my text pressed as the field's own write leaves names that write's title, and lands", async () => {
  const user = userEvent.setup({ delay: null });
  const { client, patch, priorities, writtenElsewhere } = await pageWithDescriptionEditor();
  let stored = ROWS[1]?.title ?? "";
  const title = await openTitle(user);
  await onFakeClock(async () => {
    await user.type(title, ", mine");
    stored = "Written elsewhere";
    writtenElsewhere({ title: stored });
    await user.type(title, ", more");
  });
  patch.mockImplementation(async (id, input) => {
    if (!namesStored(input.expected?.title, stored)) throw PRIORITY_TITLE_CHANGED;
    stored = input.title ?? stored;
    return { ...saved(id), title: stored };
  });
  priorities.mockImplementation(async () => writtenOver("rocq-lean", { title: stored }));
  const notice = screen.getByRole("alert", { name: "Title, changed by another person" });
  await user.click(within(notice).getByRole("button", { name: "Use my text" }));
  const mine = `${ROWS[1]?.title}, mine`;
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(patch.mock.calls.map(([, input]) => input)).toEqual([
    { expected: { title: "Written elsewhere" }, title: "Written elsewhere, more" },
    { expected: { title: ["Written elsewhere, more", "Written elsewhere"] }, title: mine },
  ]);
  await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
  expect(stored).toBe(mine);
  expect(titleHeading().textContent).toBe(mine);
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
});

test("Use my text writes the description the editor holds already, over the description it took in, and it lands", async () => {
  const { client, description, patch } = page();
  const { box, handle } = await description();
  handle.view.focus();
  patch.mockRejectedValueOnce(PRIORITY_DESCRIPTION_CHANGED);
  writeAtEnd(handle, " Mine.");
  act(() => handle.view.dom.blur());
  const notice = await screen.findByRole("alert", {
    name: "Description, changed by another person",
  });
  expect(within(notice).getByText(/Speedruns run again\. Mine\./)).toBeDefined();
  expect(box.textContent).toContain("Speedruns run again. Mine.");
  await userEvent.setup().click(within(notice).getByRole("button", { name: "Use my text" }));
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(2));
  expect(patch.mock.calls[1]?.slice(0, 2)).toEqual([
    "rocq-lean",
    {
      description: "# Rocq and Lean speed work restarted\n\nSpeedruns run again. Mine.\n",
      expected: { description: ROWS[1]?.description },
    },
  ]);
  await waitFor(() => expect(writesOf(client).rows()).toEqual([]));
  expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
});

const UNAVAILABLE = new ApiError(503, { code: "UNAVAILABLE", error: "the server is down" });

function dispatchLosing(
  attribute: "description" | "title",
  lost: string
): {
  read: () => Promise<PrioritiesV2>;
  write: (id: string, input: PatchPriorityInput) => Promise<Priority>;
  writeOver: (theirs: string) => void;
} {
  let stored = ROWS[1]?.[attribute] ?? "";
  const holding = () => (attribute === "title" ? { title: stored } : { description: stored });
  return {
    read: async () => writtenOver("rocq-lean", holding()),
    write: async (id, input) => {
      if (input[attribute] === lost) throw UNAVAILABLE;
      if (!namesStored(input.expected?.[attribute], stored)) {
        throw attribute === "title" ? PRIORITY_TITLE_CHANGED : PRIORITY_DESCRIPTION_CHANGED;
      }
      stored = input[attribute] ?? stored;
      return { ...saved(id), ...holding() };
    },
    writeOver: (theirs) => {
      stored = theirs;
    },
  };
}

const RUNS = [
  ["her last write, the write it was made on stopped", 2, false],
  ["the newest of her refused writes, the write the first was made on stopped", 3, false],
  [
    "the newest of her refused writes, the write the first was made on stopped, on the page drawn again",
    3,
    true,
  ],
] as const;

test.each(
  (["title", "description"] as const).flatMap((attribute) =>
    RUNS.map(([run, count, again]) => [attribute, run, count, again] as const)
  )
)(
  "Use my text in the %s, of %s, is made on the stopped write, which its landing lets go",
  async (attribute, _run, count, again) => {
    const user = userEvent.setup({ delay: null });
    const { backToPriority, client, description, patch, priorities } = page();
    const start = ROWS[1]?.[attribute] ?? "";
    const ends = (attribute === "title" ? [", A", "B", "C"] : [" A", " B", " C"]).slice(0, count);
    const texts = ends.map((_end, at) => {
      const typed = `${start}${ends.slice(0, at + 1).join("")}`;
      return attribute === "title" ? typed : `${typed}\n`;
    });
    const dispatch = dispatchLosing(attribute, texts[0] ?? "");
    const theirs = attribute === "title" ? "Their title" : "Their description.\n";
    patch.mockImplementation(dispatch.write);
    priorities.mockImplementation(dispatch.read);
    if (attribute === "title") {
      await description();
      const title = await openTitle(user);
      await onFakeClock(async () => {
        for (const end of ends) {
          await user.type(title, end);
          await jump(SAVE_AFTER_MS);
        }
        dispatch.writeOver(theirs);
        await stopTheLateWrite(client);
      });
    } else {
      const { handle } = await description();
      await onFakeClock(async () => {
        for (const end of ends) {
          handle.view.focus();
          writeAtEnd(handle, end);
          act(() => handle.view.dom.blur());
        }
        dispatch.writeOver(theirs);
        await stopTheLateWrite(client);
      });
    }
    const writes = writesOf(client);
    const [stopped] = writes.rows();
    expect(stopped).toMatchObject({ detail: { text: texts[0] }, status: "refused" });
    const named = `${attribute === "title" ? "Title" : "Description"}, changed by another person`;
    let notice = await screen.findByRole("alert", { name: named });
    if (again) {
      await user.click(screen.getByRole("link", { name: "‹ Priorities" }));
      await backToPriority(user);
      notice = await screen.findByRole("alert", { name: named });
    }
    const [newest, ...older] = within(notice).getAllByRole("button", {
      name: /^Use (my|this) text$/,
    });
    expect(older).toHaveLength(count - 2);
    if (newest === undefined) throw new Error("no Use my text beside the field");
    await user.click(newest);
    const used = texts.at(-1);
    await waitFor(() =>
      expect(patch.mock.calls.at(-1)?.[1]).toEqual(
        attribute === "title"
          ? { expected: { title: [theirs, texts[0]] }, title: used }
          : { description: used, expected: { description: [theirs, texts[0]] } }
      )
    );
    await waitFor(() =>
      expect(sessionStorage.getItem(`dispatch.write:${stopped?.key}`)).toBeNull()
    );
    const sent = patch.mock.calls.length;
    act(() => writes.retry(stopped?.id ?? 0));
    await waitFor(() => expect(writes.rows()).toEqual([]));
    expect(patch).toHaveBeenCalledTimes(sent);
    expect(screen.queryByRole("alert", { name: /changed by another person/ })).toBeNull();
  }
);

const DESCRIPTION_REFUSED = new ApiError(400, {
  code: "PRIORITY_INPUT",
  error: "the description is longer than a description may be",
});

test.each([
  ["the refusal", true],
  ["the server's word", false],
] as const)(
  "after a description write Dispatch refused, the editor draws the server's reading once the server cannot read the text as markdown, %s first",
  async (_first, refusedFirst) => {
    await warmMarkdownRenderer();
    const { description, patch, writtenElsewhere } = page();
    const { box, handle } = await description();
    handle.view.focus();
    const refusal = Promise.withResolvers<Priority>();
    patch.mockImplementationOnce(() => refusal.promise);
    writeAtEnd(handle, " Mine.");
    act(() => handle.view.dom.blur());
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    const refuse = () =>
      act(async () => {
        refusal.reject(DESCRIPTION_REFUSED);
        await settle();
      });
    const stored = ROWS[1]?.description ?? "";
    if (refusedFirst) await refuse();
    writtenElsewhere({ description_tree: displayTree(stored), description_tree_exact: false });
    if (!refusedFirst) await refuse();
    await waitFor(() => expect(box.textContent).not.toContain("Mine."));
    expect(box.textContent).toBe("Rocq and Lean speed work restartedSpeedruns run again.");
    expect(box.getAttribute("contenteditable")).toBe("false");
    expect(screen.getByText(/^Dispatch cannot read this description as markdown/)).toBeDefined();
    expect(patch).toHaveBeenCalledTimes(1);
  }
);

test.each([
  ["the reader's marks", "getMyState"],
  ["the priorities", "listPriorities"],
] as const)(
  "Start next in the priority's issues table, saved before, hands the focus to the error's place when Dispatch refuses %s after it",
  async (_what, refused) => {
    const user = userEvent.setup();
    restores.push(emulateChromiumFocusFixup());
    const queued = ["CORE-2", "CORE-4"].map(
      (key): IssueSummary => ({ ...issue(key, ["rocq-lean"]), labels: ["legion"], status: "todo" })
    );
    page("rocq-lean", queued, true, "", undefined, appQueryClient, true);
    const patch = answerIssuePatches().mockImplementation(async () => {
      await frameAndTasks();
      await frameAndTasks();
      spyOn(api, refused).mockRejectedValue(refusal());
      throw savedBefore;
    });
    restores.push(() => patch.mockRestore());
    await user.click(await screen.findByRole("checkbox", { name: "Select CORE-4" }));
    const bar = screen.getByRole("toolbar", { name: "Selected issues" });
    act(() => within(bar).getByRole("button", { name: "Start next" }).focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(patch).toHaveBeenCalledTimes(1));
    const words =
      refused === "getMyState" ? "Could not load issues." : "Could not load the priority.";
    await screen.findByText(words);
    await afterFrameAndTasks();
    expectReplaced(words);
  }
);
