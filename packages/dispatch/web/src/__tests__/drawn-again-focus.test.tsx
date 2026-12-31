import { afterEach, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: one `fireEvent.change` puts the reader's words in the box; user-event's own typing and paste let this shell's background reads land outside the harness's act, and the row needs the words, not the keystrokes. Every press of these rows is user-event's.
import { act, cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { type ReactNode, Suspense, useRef } from "react";
import { MemoryRouter, type NavigateFunction, useLocation, useNavigate } from "react-router-dom";

import { api } from "../api/client";
import { AuthGate } from "../app";
import { decision } from "../features/decision-card/decision-fixture";
import { answeredAsk } from "../features/inbox/ask-card-fixture";
import {
  decisionsRead,
  issueDetails,
} from "../features/issue-page/decisions-filter/decisions-fixtures";
import { PageDrawings, useRedrawLanding } from "../features/issue-page/drawing";
import { presetPath } from "../features/issue-page/issue-address";
import { THREADS_WORDS } from "../features/issue-page/page-words";
import { stubReads } from "../features/issue-page/slots/stage-fixtures";
import commentThreads from "../features/issue-page/threads/fixtures/comments-in.json";
import { buildIssuePath } from "../features/refs/page-routes";
import { focusPageMain } from "../features/shell/roving";
import { ROUTE_LOADERS } from "../route-table";
import { holdFrames, nextFrame } from "./frames";
import "../features/issue-page/IssuePage";
import "../features/issue-page/IssueOutlinePage";
import "../features/margin/Margin";

/**
 * The shell hides a page under its one Suspense fallback while a route's code loads (`app.tsx`)
 * and draws the same tree again where the reader comes back to it, so the page is never mounted
 * again and the browser has dropped the focus of what it held
 * (`features/issue-page/drawing.tsx`).
 *
 * Each row that needs the fallback holds a route of its own, since the loader keeps what it has
 * loaded for the whole process; a row whose route was already loaded fails on its own assertion
 * that the fallback was drawn.
 */ const issue = issueDetails();

const steer: { navigate?: NavigateFunction } = {};
function Steer(): null {
  steer.navigate = useNavigate();
  return null;
}

let stubs: { mockRestore(): void }[] = [];
let holdInboxCode: (() => void) | undefined;

afterEach(async () => {
  await act(async () => holdInboxCode?.());
  holdInboxCode = undefined;
  cleanup();
  for (const stub of stubs) stub.mockRestore();
  stubs = [];
});

function focusedRow(): string | null {
  return document.activeElement?.closest("[data-node-row]")?.getAttribute("data-node-id") ?? null;
}

const DRAFT = "A draft of mine.";

function askRow(): Element | null {
  return document.querySelector('[data-decisions-body] [data-node-id="ask-open"]');
}

/** The shell at `at`, signed in as alice, with the code of the route at `holds` held back: every
 *  route of the navigation loads on demand (`route-data.ts`), so a move to it leaves this page
 *  hidden under the shell's fallback until the row lets that code through. A row of this file
 *  holds a route of its own, since the loader keeps what it has loaded for the whole process. */
function shellAt(
  at: string,
  reads: "asks" | "foot" | "threads",
  holds:
    | "agents"
    | "broadcast"
    | "inbox"
    | "person"
    | "priorities"
    | "settings"
    | "unsent-edits" = "inbox"
): QueryClient {
  window.matchMedia = ((query: string) =>
    ({
      addEventListener: () => {},
      addListener: () => {},
      dispatchEvent: () => true,
      matches: false,
      media: query,
      onchange: null,
      removeEventListener: () => {},
      removeListener: () => {},
    }) as MediaQueryList) as typeof window.matchMedia;
  api.whoAmI = async () => ({ event_head: "0", kind: "user", login: "alice" });
  api.listMyReplies = async () => ({ as_of: "", limit: 0, offset: 0, rows: [], total: 0 });
  api.getCredentialPending = async () => null;
  api.getAsksWaitingCount = async () => ({ count: 0 });
  api.getMyState = async () => ({});
  api.getMyAgentState = async () => ({});
  api.listAgents = async () => [];
  api.listProjects = async () => [];
  api.listIssues = async () => [];
  const inboxCode = Promise.withResolvers<void>();
  holdInboxCode = inboxCode.resolve;
  stubs = [
    ...stubReads(),
    spyOn(ROUTE_LOADERS, holds).mockImplementation(async () => {
      await inboxCode.promise;
      return () => null;
    }),
    spyOn(api, "getIssue").mockResolvedValue(issue),
    spyOn(api, "getIssueEvents").mockResolvedValue([]),
    spyOn(api, "listSteps").mockResolvedValue({ issue: issue.key, tasks: [] }),
    spyOn(api, "listHandoffs").mockResolvedValue([]),
    spyOn(api, "getIssueSubscribers").mockResolvedValue([]),
    spyOn(api, "listProjectArchitectureSources").mockResolvedValue([]),
    spyOn(api, "getIssueCollaborators").mockResolvedValue({
      agents: [],
      issue_key: issue.key,
      legion_registry: "ok",
      people: [],
    }),
    ...(reads === "asks"
      ? [
          spyOn(api, "listIssueAsks").mockResolvedValue([
            {
              ...answeredAsk({
                answer: null,
                id: "ask-open",
                question: "Which flag?",
                state: "open",
              }),
              last_reply: null,
            },
          ]),
        ]
      : reads === "foot"
        ? [spyOn(api, "getIssueDecisions").mockResolvedValue(decisionsRead([decision("untied")]))]
        : [
            spyOn(api, "listCommentThreads").mockResolvedValue(commentThreads),
            spyOn(api, "listMessageThreads").mockResolvedValue({
              before: null,
              remaining: 0,
              threads: [],
            }),
            spyOn(api, "listAskThreads").mockResolvedValue({
              before: null,
              remaining: 0,
              threads: [],
            }),
          ]),
  ];
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  render(
    <QueryClientProvider client={client}>
      <MemoryRouter initialEntries={[at]}>
        <AuthGate />
        <Steer />
      </MemoryRouter>
    </QueryClientProvider>
  );
  return client;
}

/** The reader's trip away and Back, with the route they go to still loading its code. */
async function awayAndBack(to = "/", whileAway?: () => void): Promise<void> {
  await act(async () => steer.navigate?.(to));
  expect(
    document.querySelector('main [aria-busy="true"]'),
    "the shell drew no fallback for the route whose code is held"
  ).not.toBeNull();
  whileAway?.();
  await act(async () => steer.navigate?.(-1));
}

test("a box the reader opened keeps its words and takes the focus again when the shell draws it again", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "agents");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const field = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(field));
  await act(async () => fireEvent.change(field, { target: { value: DRAFT } }));
  expect(field.value, "the reader's words did not reach the box").toBe(DRAFT);

  await awayAndBack("/agents");
  expect(
    await screen.findByRole("textbox", { name: THREADS_WORDS.message_box }),
    "the shell drew another box rather than the one the reader opened"
  ).toBe(field);
  expect(field.value, "the box drawn again lost the reader's words").toBe(DRAFT);
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () => expect(document.activeElement, "the box drawn again took no focus").toBe(field),
    { timeout: 5_000 }
  );
});

test("a second visit to the row an address names takes that row again", async () => {
  const plain = `${presetPath(issue.key, "decisions")}?issue_page=new`;
  shellAt(`${plain}&ask=ask-open`, "asks");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  await waitFor(() => expect(focusedRow(), "the address took no row").toBe("ask-open"), {
    timeout: 5_000,
  });
  const row = askRow();

  // Away to the view's own address and back to the one that names the row: a new history entry,
  // which is a following of its own, over the tree the view already held.
  await act(async () => steer.navigate?.(plain));
  await act(async () => focusPageMain(screen.getByTestId("main-content")));
  await act(async () => steer.navigate?.(`${plain}&ask=ask-open`));
  await act(nextFrame);
  await act(nextFrame);
  expect(askRow(), "the view drew another row rather than the one it had").toBe(row);
  await waitFor(() => expect(focusedRow(), "the second visit took no row").toBe("ask-open"), {
    timeout: 5_000,
  });
});

test("a reply the reader opened in a record keeps its words and takes the focus again when the shell draws it again", async () => {
  const thread = commentThreads.threads[0];
  const comment = thread === undefined ? undefined : thread.comment;
  expect(comment, "the fixture holds no comment thread").toBeDefined();
  const entry = comment?.id ?? "";
  shellAt(
    `${buildIssuePath({ key: issue.key, kind: "threads", record: entry })}?issue_page=new`,
    "threads",
    "settings"
  );

  const reader = userEvent.setup();
  const row = await waitFor(() => {
    const drawn = document.querySelector<HTMLElement>(`[data-thread-entry="${entry}"]`);
    expect(drawn, "the record drew no entry for the fixture's comment").not.toBeNull();
    return drawn as HTMLElement;
  });
  const open = row.querySelector<HTMLElement>("button[data-entry-reply]");
  expect(open, "the entry draws no Reply").not.toBeNull();
  await reader.click(open as HTMLElement);
  const field = await waitFor(() => {
    const box = document.querySelector<HTMLTextAreaElement>(
      `[data-thread-box="${entry}"] textarea`
    );
    expect(box, "Reply opened no box").not.toBeNull();
    return box as HTMLTextAreaElement;
  });
  await waitFor(() => expect(document.activeElement, "Reply took no focus").toBe(field));
  await act(async () => fireEvent.change(field, { target: { value: DRAFT } }));

  await awayAndBack("/settings");
  expect(
    document.querySelector(`[data-thread-box="${entry}"] textarea`),
    "the shell drew another box rather than the one the reader opened"
  ).toBe(field);
  expect(field.value, "the box drawn again lost the reader's words").toBe(DRAFT);
  await act(nextFrame);
  await act(nextFrame);
  await waitFor(
    () => expect(document.activeElement, "the reply drawn again took no focus").toBe(field),
    { timeout: 5_000 }
  );
});

test("a control the reader moved to keeps the focus when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "priorities");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const field = (await screen.findByRole("textbox", {
    name: THREADS_WORDS.message_box,
  })) as HTMLTextAreaElement;
  await waitFor(() => expect(document.activeElement).toBe(field));
  // The reader goes on to the composer's own recipient filter, as a press on it leaves the box.
  const chosen = await screen.findByRole("combobox", { name: THREADS_WORDS.chooser_filter });
  await reader.click(chosen);
  expect(document.activeElement, "the reader's move left the box for nothing").toBe(chosen);

  await awayAndBack("/priorities");
  await act(nextFrame);
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.activeElement,
    "the page drawn again took the focus from the control the reader was on"
  ).toBe(chosen);
});

test("a group the reader closed stays closed when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new#b-untied`, "foot", "unsent-edits");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  const group = await waitFor(() => {
    const control = document.querySelector<HTMLElement>("[data-decisions-foot] button");
    expect(control, "the view drew no foot").not.toBeNull();
    return control as HTMLElement;
  });
  await waitFor(() =>
    expect(
      group.getAttribute("aria-expanded"),
      "the address did not open the group its decision is behind"
    ).toBe("true")
  );
  const reader = userEvent.setup();
  await reader.click(group);
  await waitFor(() =>
    expect(group.getAttribute("aria-expanded"), "the reader's press did not close the group").toBe(
      "false"
    )
  );

  await awayAndBack("/unsent-edits");
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.querySelector("[data-decisions-foot] button"),
    "the shell drew another foot rather than the one it had"
  ).toBe(group);
  expect(
    group.getAttribute("aria-expanded"),
    "the page drawn again opened the group the reader had closed"
  ).toBe("false");
});

test("a reader choosing a recipient filter cancels the pending Back focus restore", async () => {
  shellAt(`${presetPath(issue.key, "threads")}?issue_page=new`, "threads", "person");

  const reader = userEvent.setup();
  await reader.click(await screen.findByRole("button", { name: THREADS_WORDS.new_thread }));
  const box = await screen.findByRole("textbox", { name: THREADS_WORDS.message_box });
  const filter = await screen.findByRole("combobox", { name: THREADS_WORDS.chooser_filter });
  await waitFor(() => expect(document.activeElement).toBe(box));

  const frames = new Map<number, FrameRequestCallback>();
  let frame = 0;
  const queue = spyOn(window, "requestAnimationFrame").mockImplementation((run) => {
    frame += 1;
    frames.set(frame, run);
    return frame;
  });
  const drop = spyOn(window, "cancelAnimationFrame").mockImplementation((id) => {
    frames.delete(id);
  });
  try {
    await awayAndBack("/people/alice");
    expect(screen.getByRole("textbox", { name: THREADS_WORDS.message_box })).toBe(box);
    expect(screen.getByTestId("main-content").contains(filter)).toBe(true);
    expect(document.activeElement).not.toBe(box);
    expect(frames.size).toBeGreaterThan(0);

    await reader.click(filter);
    expect(document.activeElement).toBe(filter);
    await act(async () => {
      for (const run of [...frames.values()]) run(0);
    });
    expect(
      document.activeElement,
      "the pending Back restore took focus from the reader's recipient filter"
    ).toBe(filter);
  } finally {
    drop.mockRestore();
    queue.mockRestore();
  }
});

test("a preset button the reader was on keeps the focus when the shell draws the page again", async () => {
  shellAt(`${presetPath(issue.key, "decisions")}?issue_page=new`, "asks", "broadcast");

  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await waitFor(() => expect(askRow()).not.toBeNull());
  // A control of the page that belongs to no destination: the preset toolbar is a sibling of the
  // stage, so nothing but the page itself can give its focus back.
  const preset = await waitFor(() => {
    const button = document.querySelector<HTMLElement>('[data-testid="issue-presets"] button');
    expect(button, "the page drew no preset button").not.toBeNull();
    return button as HTMLElement;
  });
  await act(async () => preset.focus());
  expect(document.activeElement, "the reader's move left the preset for nothing").toBe(preset);

  await awayAndBack("/agents/broadcasts/b1");
  await screen.findByTestId("issue-column");
  await act(nextFrame);
  await act(nextFrame);
  expect(
    document.querySelector('[data-testid="issue-presets"] button'),
    "the shell drew another toolbar rather than the one it had"
  ).toBe(preset);
  await waitFor(
    () =>
      expect(
        document.activeElement,
        "the page drawn again took the focus from the preset the reader was on"
      ).toBe(preset),
    { timeout: 5_000 }
  );
});

function renderRedrawShell(children: ReactNode): void {
  const routeCode = new Promise<never>(() => {});

  function HoldRoute(): null {
    if (useLocation().pathname === "/held") throw routeCode;
    return null;
  }

  function Shell(): ReactNode {
    const main = useRef<HTMLElement>(null);
    return (
      <main ref={main} tabIndex={-1}>
        <Suspense fallback={<p aria-busy="true">Route loading</p>}>
          <PageDrawings page={main}>
            <HoldRoute />
            {children}
          </PageDrawings>
        </Suspense>
      </main>
    );
  }

  render(
    <MemoryRouter initialEntries={["/outline"]}>
      <Shell />
      <Steer />
    </MemoryRouter>
  );
}

async function redrawHeldRoute(
  saved?: HTMLElement,
  beforeFrame?: () => Promise<void>
): Promise<void> {
  const release = holdFrames();
  try {
    await awayAndBack("/held", () => {
      if (saved === undefined) return;
      expect(saved.isConnected).toBe(true);
      act(() => saved.blur());
      expect(document.activeElement).toBe(document.body);
    });
    expect(screen.queryByText("Route loading")).toBeNull();
    const main = screen.getByRole("main");
    act(() => focusPageMain(main));
    expect(document.activeElement).toBe(main);
    await beforeFrame?.();
  } finally {
    await release();
  }
}

function RedrawDestination({
  address,
  children,
  land,
  placing,
  refuse = () => {},
}: {
  address?: string;
  children: ReactNode;
  land: (until: AbortSignal) => void;
  placing: "address" | "outline";
  refuse?: () => void;
}): ReactNode {
  const surface = useRef<HTMLDivElement>(null);
  useRedrawLanding(surface, placing, land, refuse);
  return (
    <div data-address-reveal={address} ref={surface}>
      {children}
    </div>
  );
}

test("a claimed redraw is aborted when its visit ends", async () => {
  const land = mock((_until: AbortSignal) => {});
  renderRedrawShell(
    <RedrawDestination land={land} placing="outline">
      <button type="button">Outline target</button>
    </RedrawDestination>
  );
  const target = screen.getByRole("button", { name: "Outline target" });

  await redrawHeldRoute();
  expect(land).toHaveBeenCalledTimes(1);
  const until = land.mock.calls[0]?.[0];
  expect(until?.aborted).toBe(false);

  await act(async () => steer.navigate?.("/outline?visit=next"));
  expect(screen.getByRole("button", { name: "Outline target" })).toBe(target);
  expect(document.activeElement).toBe(screen.getByRole("main"));
  expect(until?.aborted).toBe(true);
});

test("a second Back before the redraw frame leaves focus with the new visit", async () => {
  const land = mock();
  renderRedrawShell(
    <>
      <button type="button">Page tools</button>
      <RedrawDestination land={land} placing="outline">
        <button type="button">Outline target</button>
      </RedrawDestination>
    </>
  );
  const main = screen.getByRole("main");
  const saved = screen.getByRole("button", { name: "Page tools" });
  await act(async () => steer.navigate?.("/outline?visit=first"));
  act(() => saved.focus());
  expect(saved).toHaveFocus();

  await redrawHeldRoute(saved, async () => {
    await act(async () => steer.navigate?.(-1));
    expect(main).toHaveFocus();
    expect(screen.getByRole("button", { name: "Page tools" })).toBe(saved);
  });

  expect(main).toHaveFocus();
  expect(land).not.toHaveBeenCalled();
});

test("the addressed destination takes focus ahead of the outline fallback on Back", async () => {
  const outlineLand = mock(() => screen.getByRole("button", { name: "Outline target" }).focus());
  renderRedrawShell(
    <>
      <RedrawDestination land={outlineLand} placing="outline">
        <button type="button">Outline target</button>
      </RedrawDestination>
      <RedrawDestination
        address="reply"
        land={() => screen.getByRole("button", { name: "Address target" }).focus()}
        placing="address"
      >
        <button type="button">Address target</button>
      </RedrawDestination>
    </>
  );
  const addressed = screen.getByRole("button", { name: "Address target" });

  await redrawHeldRoute();
  expect(document.activeElement).toBe(addressed);
  expect(outlineLand).not.toHaveBeenCalled();
});

test("a surviving outline control keeps focus while the addressed row is folded", async () => {
  const land = mock();
  const refuse = mock();
  renderRedrawShell(
    <>
      <RedrawDestination address="folded-reply" land={land} placing="address" refuse={refuse}>
        <div role="tree">
          <div data-node-id="comment-1" data-node-row="" role="treeitem" tabIndex={-1}>
            <button type="button">Let close</button>
          </div>
        </div>
      </RedrawDestination>
      <button type="button">Page tools</button>
    </>
  );
  const control = screen.getByRole("button", { name: "Let close" });
  const main = screen.getByRole("main");
  const mainFocusOut: (EventTarget | null)[] = [];
  main.addEventListener("focusout", (event) => {
    if (event.target === main) mainFocusOut.push(event.relatedTarget);
  });
  act(() => control.focus());
  expect(document.activeElement).toBe(control);

  await redrawHeldRoute(control);
  expect(screen.getByRole("button", { name: "Let close" })).toBe(control);
  expect(document.activeElement).toBe(control);
  expect(mainFocusOut).toEqual([control]);
  expect(refuse).not.toHaveBeenCalled();
  expect(land).not.toHaveBeenCalled();

  const next = screen.getByRole("button", { name: "Page tools" });
  act(() => next.focus());
  expect(document.activeElement).toBe(next);
  expect(refuse).not.toHaveBeenCalled();
});
