import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { issueQuery } from "../../api/queries";
import type {
  Ask,
  IssueAskRow,
  IssueCheckResults,
  IssueCoverage,
  IssueDecisions,
  IssueDetails,
  LegionIssueResponse,
} from "../../api/types";
import { ASK_DECLINE_WORDS, ASK_FORM_WORDS, ASK_HAND_ON_WORDS } from "../ask-body/ask-body-words";
import { DocumentRuntime } from "../doc/runtime";
import { IssuePage } from "../issue/IssuePage";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { FocusedNodeProvider } from "../issue-page/focused-node";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { HeaderSlot } from "../issue-page/slots/header";
import { AppProviders } from "../issue-page/slots/stage-fixtures";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { parseIssuePath } from "../refs/routes";
import { useKeymapScope } from "../shell/keymap";
import DashboardTab from "./DashboardTab";
import asksOpenBody from "./fixtures/asks-open.json";
import coverageBody from "./fixtures/coverage.json";
import decisionsBody from "./fixtures/decisions.json";
import issueBody from "./fixtures/issue.json";
import legionBody from "./fixtures/legion-issue/configured-false.json";
import resultsBody from "./fixtures/results.json";
import type { DashboardPage } from "./WaitingList";

// The focus stays in Dashboard's list of what waits when the item that holds it leaves because
// the reader's Answer, Decline or Hand on succeeded, and moves nowhere for a refused or cancelled
// write or for an item that leaves while the focus is outside it. Each case draws Dashboard
// itself, on today's page and on the new page, over a fake client whose store changes as the
// server would: a write that lands takes its ask out of the store, and the item leaves when the
// asks are read again after it, as the page's `invalidateOwnerReads` reads them. Each act is the
// reader's, by keyboard or by pointer (`@testing-library/user-event`). The cases through the
// Decline dialog run with Chromium's blur of a control that turns disabled
// (`emulateChromiumFocusFixup`), as the dialog's Decline to answer does while its decline is out.

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const KEY = "ACME-1";
const READER = "alice";

/** The page each case is drawn on, with the words its title ends with. */
const PAGES: readonly (readonly [DashboardPage, string])[] = [
  ["today", "on today's page"],
  ["new", "on the new page"],
];

/** What the server holds and answers, which a write changes as it would. */
interface Store {
  asks: IssueAskRow[];
  /** Holds every write of the reader's until it settles, where a case sets it. */
  writesHeld?: Promise<void>;
  readonly coverage: IssueCoverage;
  readonly decisions: IssueDecisions;
  readonly issue: IssueDetails;
  readonly results: IssueCheckResults;
}

/** A store of `count` questions that wait on the reader and nothing else, the newest the one
 *  with the highest number (`q-<n>`), so the list draws `q-<count - 1>` first. */
function questions(count: number): Store {
  const base = (asksOpenBody as unknown as IssueAskRow[]).find(
    (ask) =>
      ask.kind === "question" &&
      ask.waiting_on === "human" &&
      ask.waiting_on_person === READER &&
      (ask.options ?? []).length === 0
  );
  if (base === undefined) throw new Error("the asks fixture holds no question for the reader");
  const issue = structuredClone(issueBody) as unknown as IssueDetails;
  return {
    asks: Array.from({ length: count }, (_, index) => ({
      ...structuredClone(base),
      asked_of_at: null,
      created_at: `2026-11-25T10:${String(index).padStart(2, "0")}:00Z`,
      edited_at: null,
      id: `q-${index}`,
      last_reply: null,
    })),
    coverage: structuredClone(coverageBody) as unknown as IssueCoverage,
    decisions: { ...(structuredClone(decisionsBody) as unknown as IssueDecisions), decisions: [] },
    // No approval stands on the issue's documents, so no stale approval is an item.
    issue: {
      ...issue,
      artifacts: (issue.artifacts ?? []).map((artifact) => ({ ...artifact, approval: undefined })),
    },
    results: structuredClone(resultsBody) as unknown as IssueCheckResults,
  };
}

const spies: { mockRestore: () => void }[] = [];
afterEach(() => {
  for (const spy of spies.splice(0)) spy.mockRestore();
});

/** The refusal a write the server turns down answers: the question closed under it, as K2 and
 *  K3 of `waiting-timing.test.tsx` refuse an answer. */
const REFUSAL = new ApiError(409, { code: "ASK_CLOSED", error: "This question is closed." });

/** How the server answers the reader's writes: each lands and takes its ask out of what waits
 *  on the reader, or `refused` turns each down. */
function serveWrites(store: Store, refused = false): void {
  const settle = async (id: string, change: (ask: IssueAskRow) => IssueAskRow | undefined) => {
    await store.writesHeld;
    if (refused) throw REFUSAL;
    const ask = store.asks.find((one) => one.id === id);
    if (ask === undefined) throw new Error(`the store holds no ask ${id}`);
    store.asks = store.asks.flatMap((one) => {
      if (one.id !== id) return [one];
      const changed = change(one);
      return changed === undefined ? [] : [changed];
    });
    return ask;
  };
  spies.push(
    spyOn(api, "answerAsk").mockImplementation(async (id, input) => {
      const ask = await settle(id, () => undefined);
      return {
        ...ask,
        answer: { at: "2026-11-25T11:00:00Z", selected: [], text: input.text ?? "", user: READER },
        state: "answered",
      } as unknown as Ask;
    }),
    spyOn(api, "declineAsk").mockImplementation(async (id) => {
      const ask = await settle(id, () => undefined);
      return {
        ...ask,
        resolution: {
          actor: { id: READER, kind: "user" },
          at: "2026-11-25T11:00:00Z",
          kind: "declined",
          reason: "",
        },
        state: "resolved",
      } as unknown as Ask;
    }),
    spyOn(api, "handAskTo").mockImplementation(async (id, askedOf) => {
      const ask = await settle(id, (one) => ({
        ...one,
        asked_of: askedOf,
        waiting_on_person: askedOf,
      }));
      return { ...ask, asked_of: askedOf, waiting_on_person: askedOf } as never;
    })
  );
}

/** The fake client: each read answers what `store` holds when it is made. */
function serve(store: Store): void {
  spies.push(
    spyOn(api, "whoAmI").mockImplementation(async () => ({ kind: "user", login: READER }) as never),
    spyOn(api, "getIssue").mockImplementation(async () => store.issue),
    spyOn(api, "listIssueAsks").mockImplementation(async () => store.asks),
    spyOn(api, "getIssueDecisions").mockImplementation(async () => store.decisions),
    spyOn(api, "listComments").mockImplementation(async () => [] as never),
    spyOn(api, "getIssueCoverage").mockImplementation(async () => store.coverage),
    spyOn(api, "getIssueResults").mockImplementation(async () => store.results),
    spyOn(api, "listMyReplies").mockImplementation(async () => ({ rows: [] }) as never),
    spyOn(api, "listHandoffs").mockImplementation(async () => []),
    spyOn(api, "getReferenceTargets").mockImplementation(async () => ({ targets: [] }) as never),
    spyOn(api, "listUsers").mockImplementation(
      async () => [{ login: READER }, { login: "bob" }] as never
    )
  );
}

/** Dashboard on `page` over `store`, as the page draws it: today's inside the shell's main
 *  region, which takes the focus and is no Tab stop (`app.tsx`'s `main-content`), and the new
 *  page's under the page's focused node. */
function draw(store: Store, page: DashboardPage) {
  serve(store);
  const client = new QueryClient({
    // The app's own stale time (`main.tsx`), so a part that mounts as a read lands reads nothing
    // again.
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: 30_000 } },
  });
  // Legion's state comes over the live socket, which this case does not open: no daemon runs.
  client.setQueryData(legionIssueQuery(KEY).queryKey, legionBody as LegionIssueResponse);
  const dashboard = <DashboardTab issueKey={KEY} page={page} />;
  const shell: ReactNode =
    page === "today" ? (
      <main id="main-content" tabIndex={-1}>
        {dashboard}
      </main>
    ) : (
      <FocusedNodeProvider>{dashboard}</FocusedNodeProvider>
    );
  const view = render(
    <MemoryRouter>
      <AppProviders client={client}>{shell}</AppProviders>
    </MemoryRouter>
  );
  return { client, user: userEvent.setup(), view };
}

/** Dashboard's address, where both pages open it. */
const DASHBOARD_PATH = `/issues/${KEY}/dashboard`;

/** Pushes the `issue` scope, which the new page's view row pushes (`useIssueKeymap.ts`): the
 *  header's keys register into it, and fire only while it is on. */
function IssueScope(): null {
  useKeymapScope("issue");
  return null;
}

/** The new page's header slot, which registers the page's header keys (`useHeaderKeys`), over
 *  the issue's read once it has answered, as the page's root mounts it. */
function NewPageHeader(): ReactNode {
  const issue = useQuery(issueQuery(KEY)).data;
  const route = parseIssuePath(DASHBOARD_PATH, "");
  return issue === undefined || route === undefined ? null : (
    <HeaderSlot issue={issue} route={route} />
  );
}

/** The reads the page around Dashboard makes beside Dashboard's own: the reader's state of the
 *  issue, the projects, the project's architecture sources and the issue's subscribers, each
 *  answered empty. */
function servePage(): void {
  spies.push(
    spyOn(api, "getMyState").mockImplementation(async () => ({
      [KEY]: { dismissed: [], last_read_seq: 0, pinned: false, seq: 0 },
    })),
    spyOn(api, "listProjects").mockImplementation(async () => []),
    spyOn(api, "listProjectArchitectureSources").mockImplementation(async () => []),
    spyOn(api, "getIssueSubscribers").mockImplementation(async () => [])
  );
}

/** Dashboard on `page` over `store` under the page's own header keys, inside the shell's main
 *  region: today's page whole at Dashboard's address, whose header keys `IssuePage.tsx`
 *  registers, and the new page's header slot beside Dashboard under the page's `issue` scope. */
function drawUnderPageKeys(store: Store, page: DashboardPage) {
  serve(store);
  servePage();
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false, staleTime: 30_000 } },
  });
  client.setQueryData(legionIssueQuery(KEY).queryKey, legionBody as LegionIssueResponse);
  const shell: ReactNode =
    page === "today" ? (
      <DocumentRuntime.Provider value={fakeDocumentRuntime().runtime}>
        <Routes>
          <Route element={<IssuePage />} path="/issues/:key/*" />
        </Routes>
      </DocumentRuntime.Provider>
    ) : (
      <>
        <IssueScope />
        <NewPageHeader />
        <FocusedNodeProvider>
          <DashboardTab issueKey={KEY} page="new" />
        </FocusedNodeProvider>
      </>
    );
  const view = render(
    <MemoryRouter initialEntries={[DASHBOARD_PATH]}>
      <AppProviders client={client}>
        <main id="main-content" tabIndex={-1}>
          {shell}
        </main>
      </AppProviders>
    </MemoryRouter>
  );
  return { client, user: userEvent.setup(), view };
}

/** The item of the question `q-<n>`. */
function item(id: string): HTMLElement {
  return screen.getByTestId(`dashboard-item-question-${id}`);
}

/** The test id of each item drawn, in the order drawn. */
function drawnIds(): string[] {
  return [...document.querySelectorAll('[data-testid^="dashboard-item-"]')].map(
    (drawn) => drawn.getAttribute("data-testid") ?? ""
  );
}

/** Waits until the list draws the questions `ids`, in that order. */
async function expectDrawn(ids: readonly string[]): Promise<void> {
  await waitFor(() => expect(drawnIds()).toEqual(ids.map((id) => `dashboard-item-question-${id}`)));
}

/** Waits until the question `id` has left the list. */
async function expectGone(id: string): Promise<void> {
  await waitFor(() => expect(screen.queryByTestId(`dashboard-item-question-${id}`)).toBeNull());
}

/**
 * Makes a focused closed `<select>` take the keys Chromium steps it by on Linux and Windows,
 * which neither happy-dom nor user-event does: ArrowDown picks the next option, and a letter the
 * next option whose words start with it, each with `input` and `change` in the key's own task, as
 * the page hears them from the reader. Returns what removes it.
 */
function emulateClosedSelectKeys(): () => void {
  const step = (event: KeyboardEvent) => {
    const select = event.target;
    if (!(select instanceof HTMLSelectElement) || select.multiple || event.defaultPrevented) return;
    const options = [...select.options].filter((option) => !option.disabled);
    const after = options.filter((option) => option.index > select.selectedIndex);
    const letter = event.key.length === 1 ? event.key.toLowerCase() : undefined;
    const next =
      event.key === "ArrowDown"
        ? after[0]
        : letter === undefined
          ? undefined
          : [...after, ...options].find((option) =>
              option.text.trim().toLowerCase().startsWith(letter)
            );
    if (next === undefined || next.selected) return;
    next.selected = true;
    select.dispatchEvent(new Event("input", { bubbles: true }));
    select.dispatchEvent(new Event("change", { bubbles: true }));
  };
  document.addEventListener("keydown", step);
  return () => document.removeEventListener("keydown", step);
}

function answerBox(element: HTMLElement): HTMLTextAreaElement {
  const box = element.querySelector<HTMLTextAreaElement>("[data-ask-answer]");
  if (box === null) throw new Error("the question draws no answer box");
  return box;
}

/** Presses Tab, or Shift+Tab, until `target` holds the focus. */
async function tabTo(user: UserEvent, target: HTMLElement, shift = false): Promise<void> {
  for (let press = 0; press < 40 && document.activeElement !== target; press += 1) {
    await user.tab({ shift });
  }
  if (document.activeElement !== target) {
    throw new Error(`${shift ? "Shift+Tab" : "Tab"} did not reach ${target.outerHTML}`);
  }
}

/** A keyboard Answer of the question in `element`: its words typed in the answer box, then
 *  Ctrl+Enter. */
async function answerByKeyboard(user: UserEvent, element: HTMLElement): Promise<void> {
  await user.click(answerBox(element));
  await user.keyboard("Newest first.");
  await user.keyboard("{Control>}{Enter}{/Control}");
}

/** Opens Decline to answer of the question in `element` by keyboard, from its answer box, and
 *  answers the dialog once its note field holds the focus. */
async function openDecline(user: UserEvent, element: HTMLElement): Promise<HTMLElement> {
  await user.click(answerBox(element));
  await tabTo(user, within(element).getByRole("button", { name: ASK_DECLINE_WORDS.decline }));
  await user.keyboard("{Enter}");
  const dialog = await within(element).findByRole("dialog", { name: ASK_DECLINE_WORDS.decline });
  await waitFor(() => expect(document.activeElement).toBe(dialog.querySelector("textarea")));
  return dialog;
}

/** Hands the question in `element` to bob through its picker, reached by keyboard from its
 *  answer box, once the picker offers the people. */
async function handOnByKeyboard(user: UserEvent, element: HTMLElement): Promise<HTMLElement> {
  const picker = within(element).getByRole("combobox", { name: ASK_HAND_ON_WORDS.hand_to });
  await user.click(answerBox(element));
  await tabTo(user, picker, true);
  await waitFor(() => expect(within(picker).getByRole("option", { name: "bob" })).toBeTruthy());
  await user.selectOptions(picker, "bob");
  return picker;
}

/** Waits until no read the case started is out, so none answers after the case. */
async function settled(client: QueryClient): Promise<void> {
  await waitFor(() => expect(client.isFetching()).toBe(0));
}

for (const [page, where] of PAGES) {
  test(`a keyboard Answer that takes its item away puts the focus on the item after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await answerByKeyboard(user, item("q-1"));
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`a keyboard Answer on the last item puts the focus on the item before it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await answerByKeyboard(user, item("q-0"));
      await expectGone("q-0");
      expect(document.activeElement, "the focus is not on the item before it").toBe(item("q-1"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`a keyboard Answer on the only item puts the focus on the heading, which is no Tab stop, ${where}`, async () => {
    const store = questions(1);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-0"]);
      await answerByKeyboard(user, item("q-0"));
      await expectGone("q-0");
      const heading = screen.getByRole("heading", { name: DASHBOARD_WORDS.parts.waiting });
      expect(document.activeElement, "the focus is not on the heading").toBe(heading);
      expect(heading.getAttribute("tabindex"), "the heading is a Tab stop").toBe("-1");
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`a keyboard Answer on the fifth of seven items puts the focus on the sixth item, drawn in its place, ${where}`, async () => {
    const store = questions(7);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-6", "q-5", "q-4", "q-3", "q-2"]);
      await answerByKeyboard(user, item("q-2"));
      await expectDrawn(["q-6", "q-5", "q-4", "q-3", "q-1"]);
      expect(
        document.activeElement,
        "the focus is not on the sixth item, drawn in the fifth's place"
      ).toBe(item("q-1"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`Decline to answer through its dialog, by keyboard, puts the focus on the item after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const dialog = await openDecline(user, item("q-1"));
      await tabTo(user, within(dialog).getByRole("button", { name: ASK_DECLINE_WORDS.decline }));
      await user.keyboard("{Enter}");
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await settled(client);
    } finally {
      stopFocusFixup();
      view.unmount();
    }
  });

  test(`Hand on through its picker, by keyboard, puts the focus on the item after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await handOnByKeyboard(user, item("q-1"));
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`an Answer by the pointer puts the focus on the item after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const answered = item("q-1");
      await user.click(answerBox(answered));
      await user.keyboard("Newest first.");
      await user.click(within(answered).getByRole("button", { name: ASK_FORM_WORDS.answer }));
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`a refused Answer keeps its item and moves no focus, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store, true);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const refused = item("q-1");
      await user.click(answerBox(refused));
      await user.keyboard("Newest first.");
      const answer = within(refused).getByRole("button", { name: ASK_FORM_WORDS.answer });
      await tabTo(user, answer);
      await user.keyboard("{Enter}");
      await within(refused).findByRole("alert");
      await settled(client);
      await expectDrawn(["q-2", "q-1", "q-0"]);
      expect(document.activeElement, "the focus is not on the item's own Answer").toBe(answer);
    } finally {
      view.unmount();
    }
  });

  test(`a refused Hand on keeps its item and moves no focus, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store, true);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const refused = item("q-1");
      const picker = await handOnByKeyboard(user, refused);
      await within(refused).findByRole("alert");
      await settled(client);
      await expectDrawn(["q-2", "q-1", "q-0"]);
      expect(document.activeElement, "the focus is not on the item's own picker").toBe(picker);
    } finally {
      view.unmount();
    }
  });

  test(`a cancelled Decline to answer keeps its item and moves no focus, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    const stopFocusFixup = emulateChromiumFocusFixup();
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const cancelled = item("q-1");
      const trigger = within(cancelled).getByRole("button", { name: ASK_DECLINE_WORDS.decline });
      const dialog = await openDecline(user, cancelled);
      await tabTo(user, within(dialog).getByRole("button", { name: ASK_DECLINE_WORDS.cancel }));
      await user.keyboard("{Enter}");
      await waitFor(() => expect(within(cancelled).queryByRole("dialog")).toBeNull());
      await settled(client);
      await expectDrawn(["q-2", "q-1", "q-0"]);
      expect(api.declineAsk).not.toHaveBeenCalled();
      expect(document.activeElement, "the focus is not on the item's own Decline to answer").toBe(
        trigger
      );
    } finally {
      stopFocusFixup();
      view.unmount();
    }
  });

  test(`an item that leaves while the focus is on a control outside the list moves no focus, ${where}`, async () => {
    const store = questions(3);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await user.click(answerBox(item("q-1")));
      const outside = await screen.findByRole("button", {
        name: new RegExp(`^${DASHBOARD_WORDS.tiles.met}`),
      });
      await user.click(outside);
      expect(document.activeElement, "the tile's button did not take the focus").toBe(outside);
      // Another party answers the question, and the asks are read again.
      store.asks = store.asks.filter((ask) => ask.id !== "q-1");
      act(() => {
        void client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await expectGone("q-1");
      await settled(client);
      expect(document.activeElement, "the focus is not on the control outside the list").toBe(
        outside
      );
    } finally {
      view.unmount();
    }
  });

  test(`an item that leaves while the focus is in another item moves no focus, ${where}`, async () => {
    const store = questions(3);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const other = answerBox(item("q-0"));
      await user.click(other);
      // Another party answers the question, and the asks are read again.
      store.asks = store.asks.filter((ask) => ask.id !== "q-1");
      act(() => {
        void client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await expectGone("q-1");
      await settled(client);
      expect(document.activeElement, "the focus is not on the other item's control").toBe(other);
    } finally {
      view.unmount();
    }
  });

  test(`an item the focus was handed to that then leaves hands the focus on again, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await answerByKeyboard(user, item("q-1"));
      await expectGone("q-1");
      expect(document.activeElement, "the first Answer did not hand the focus on").toBe(
        item("q-0")
      );
      // Another party answers the question whose item holds the focus, and the asks are read
      // again: nothing moves the focus between the two removals.
      store.asks = store.asks.filter((ask) => ask.id !== "q-0");
      act(() => {
        void client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await expectGone("q-0");
      expect(
        document.activeElement,
        "the focus is not on the item before the second item's place"
      ).toBe(item("q-2"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`an item that leaves after the focus went from it to a control outside the list, then to nothing, moves no focus, ${where}`, async () => {
    const store = questions(3);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      const outside = await screen.findByRole("button", {
        name: new RegExp(`^${DASHBOARD_WORDS.tiles.met}`),
      });
      // The focus goes into the last item, then by Tab out of the list to the tile's button, then
      // by a click on blank space to nothing.
      await user.click(answerBox(item("q-0")));
      await tabTo(user, outside);
      await user.click(document.body);
      expect(document.activeElement, "the click on blank space left the focus somewhere").toBe(
        document.body
      );
      // Another party answers the question, and the asks are read again.
      store.asks = store.asks.filter((ask) => ask.id !== "q-0");
      act(() => {
        void client.invalidateQueries({ queryKey: ["asks", KEY] });
      });
      await expectGone("q-0");
      await settled(client);
      expect(document.activeElement, "the item's going pulled the focus back into the list").toBe(
        document.body
      );
    } finally {
      view.unmount();
    }
  });

  test(`an Answer by keyboard whose item leaves while the window is away puts the focus on the item after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    const write = Promise.withResolvers<void>();
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      // The Answer is held until the reader has switched away.
      store.writesHeld = write.promise;
      await answerByKeyboard(user, item("q-1"));
      await waitFor(() => expect(api.answerAsk).toHaveBeenCalled());
      const box = answerBox(item("q-1"));
      expect(document.activeElement, "the answer box does not hold the focus").toBe(box);
      // The reader switches to another window: the document has the focus no more, and the
      // answer box hears it leave for nothing while it stays in the page.
      spies.push(spyOn(document, "hasFocus").mockReturnValue(false));
      act(() => {
        box.dispatchEvent(new FocusEvent("blur", { relatedTarget: null }));
        box.dispatchEvent(new FocusEvent("focusout", { bubbles: true, relatedTarget: null }));
      });
      // The Answer lands, and the asks read again take its item away.
      write.resolve();
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await settled(client);
    } finally {
      write.resolve();
      view.unmount();
    }
  });

  test(`an Answer by keyboard whose read brings a new item above it puts the focus on the item now in its place, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      // Another party asks a newer question meanwhile, which the read the Answer sends brings.
      const base = store.asks[0] as IssueAskRow;
      store.asks = [...store.asks, { ...base, created_at: "2026-11-25T11:00:00Z", id: "q-new" }];
      await answerByKeyboard(user, item("q-1"));
      await expectDrawn(["q-new", "q-2", "q-0"]);
      expect(
        document.activeElement,
        "the focus is not on the item now in the answered item's place"
      ).toBe(item("q-0"));
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`an Answer by keyboard on the first item, while a new item arrives above it, puts the focus on the item that stood after it, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      // Another party asks a newer question meanwhile, which the read the Answer sends brings.
      const base = store.asks[0] as IssueAskRow;
      store.asks = [...store.asks, { ...base, created_at: "2026-11-25T11:00:00Z", id: "q-new" }];
      await answerByKeyboard(user, item("q-2"));
      await expectDrawn(["q-new", "q-1", "q-0"]);
      expect(document.activeElement, "the focus is not on the item that stood after it").toBe(
        item("q-1")
      );
      await settled(client);
    } finally {
      view.unmount();
    }
  });

  test(`a letter key and an arrow key, pressed after a keyboard answer has handed the focus on, hand no question on and send no write, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const { client, user, view } = draw(store, page);
    const stopSelectKeys = emulateClosedSelectKeys();
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      await answerByKeyboard(user, item("q-1"));
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      // Every read is in, the people a Hand to select reads once it takes the focus among them,
      // so a key that reached a select would have someone to hand its question to.
      await settled(client);
      await user.keyboard("b");
      await user.keyboard("{ArrowDown}");
      await settled(client);
      expect(api.handAskTo, "a key handed a question on").not.toHaveBeenCalled();
      expect(api.declineAsk, "a key declined a question").not.toHaveBeenCalled();
      expect(api.answerAsk, "a key sent an answer").toHaveBeenCalledTimes(1);
      await expectDrawn(["q-2", "q-0"]);
      expect(
        store.asks.find((ask) => ask.id === "q-0")?.waiting_on_person,
        "the question no longer waits on the reader"
      ).toBe(READER);
    } finally {
      stopSelectKeys();
      view.unmount();
    }
  });

  test(`2 and Shift+P, pressed after a keyboard answer has handed the focus on, write no priority and no pin under the page's header keys, and 2 on main-content still writes the priority, ${where}`, async () => {
    const store = questions(3);
    serveWrites(store);
    const priority = answerIssuePatches().mockImplementation(
      async (_key, input) => ({ ...store.issue, ...input }) as never
    );
    const pin = spyOn(api, "putIssueState").mockImplementation(async () => ({
      dismissed: [],
      last_read_seq: 0,
      pinned: true,
      seq: 1,
    }));
    spies.push(pin);
    const { client, user, view } = drawUnderPageKeys(store, page);
    try {
      await expectDrawn(["q-2", "q-1", "q-0"]);
      // The header draws the priority the digits write, so the keys are offered.
      await screen.findByRole("combobox", { name: new RegExp(`^Priority of ${KEY}`) });
      await answerByKeyboard(user, item("q-1"));
      await expectGone("q-1");
      expect(document.activeElement, "the focus is not on the item after it").toBe(item("q-0"));
      await user.keyboard("2");
      await user.keyboard("{Shift>}P{/Shift}");
      await settled(client);
      expect(
        { pin: pin.mock.calls.length, priority: priority.mock.calls.length },
        "a key wrote the issue's priority or its pin"
      ).toEqual({ pin: 0, priority: 0 });
      // The page's main region holds the asks and is no item, so a digit there is the page's.
      const main = document.getElementById("main-content");
      act(() => main?.focus());
      expect(document.activeElement, "the main region did not take the focus").toBe(main);
      await user.keyboard("2");
      await waitFor(() =>
        expect(priority, "2 on the main region wrote no priority").toHaveBeenCalledWith(
          KEY,
          expect.objectContaining({ priority: 2 }),
          expect.anything()
        )
      );
      await settled(client);
    } finally {
      view.unmount();
    }
  });
}
