import { jest, type Mock, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, useState } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation } from "react-router-dom";
import { tick } from "../../../__tests__/fake-clock";
import { type HeldStream, holdStreams } from "../../../__tests__/held-streams";
import { standInLine } from "../../../__tests__/line-stand-in";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { MIN_REFETCH_INTERVAL_MS, refreshQueries } from "../../../api/query-refresh";
import type { SearchResult } from "../../../api/types";
import { SearchPalette } from "../../search/SearchPalette";
import { searchAnswer } from "../../search/search-fixture";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { GoingOnPage } from "../page/GoingOnPage";
import { resetPanel } from "../panel/panel-store";
import { SidePanel } from "../panel/SidePanel";
import { usePanelOpen } from "../panel/side-panel-loader";
import type { ApprovalMode, RunLevel } from "../RunControls";
import { callRow, changePlan, changeRun, newIssueCall, planRow, runGone } from "./plan-fixture";
import type { ChangePlan, ChangeRun, PlanRow } from "./run-api";
import { resetKeptRun } from "./run-store";

export const RUN_ROUTE = "/api/v2/going-runs/{id}";
export const PAGE = "/projects/DEMO/issues";
export const ASKED = "set DEMO-15 to P1";
export const DO_ROW = "search-option-do";

export const astrolabe: SearchResult = {
  href: "/issues/DEMO-3",
  id: "DEMO-3",
  kind: "issue",
  owner: { key: "DEMO-3", kind: "issue", status: "todo", title: "Astrolabe history" },
  rank: 1,
  snippet: "Astrolabe history",
};

export const threeRows: readonly PlanRow[] = [
  planRow(0),
  newIssueCall(1, { parent: "DEMO-1", title: "Parse footnotes" }),
  planRow(2, {
    after: { parent: "$1" },
    before: { parent: "DEMO-1" },
    fields: ["parent"],
    needs: [1],
  }),
];

export interface Sent {
  readonly body: unknown;
  readonly key: string | undefined;
  readonly method: string;
  readonly path: string;
}

export type Answer = (body: unknown) => unknown;

// The answer to a read of another route than a run's, given its path parameters and its query.
export type ReadAnswer = (params: { readonly id?: string }, query: unknown) => unknown;

export interface Reopening {
  readonly forgetReads?: boolean;
  readonly login?: string;
  readonly path?: string;
}

export interface LineAsked {
  readonly context: unknown;
  readonly words: string;
}

export interface Bar extends StandIn {
  readonly onClose: Mock<() => void>;
  // The live feed starts again without its whole replay, as when the person loses a project:
  // the page reads each query again, a query read in the last second once that second is over.
  readonly readAll: () => Promise<void>;
  readonly user: UserEvent;
  readonly reopen: (reopening?: Reopening) => void;
  readonly restore: () => void;
  readonly searchAgain: (hits: readonly SearchResult[]) => Promise<void>;
}

export const ASKER = "ana@example.com";

export function levelOf(body: unknown): RunLevel {
  const level = typeof body === "object" && body !== null ? Reflect.get(body, "level") : undefined;
  return level === "fast" || level === "deep" ? level : "standard";
}

export function modeOf(body: unknown, saved: ApprovalMode = "ask"): ApprovalMode {
  const mode = typeof body === "object" && body !== null ? Reflect.get(body, "mode") : undefined;
  return mode === "ask" || mode === "auto_review" ? mode : saved;
}

export function wordsOf(body: unknown): string {
  const words = typeof body === "object" && body !== null ? Reflect.get(body, "words") : "";
  return typeof words === "string" ? words : "";
}

export interface StandInOptions {
  // The answer of the person's saved approval mode; by default the mode savedMode names.
  readonly approvalMode?: () => Promise<{ readonly mode: ApprovalMode }>;
  readonly asks?: boolean;
  readonly canAnswer?: boolean;
  readonly canChange?: boolean;
  readonly capabilityAfter?: Promise<void>;
  readonly hits?: readonly SearchResult[];
  // What each run that POST /api/v2/going-runs makes holds beside its level, mode and words.
  readonly made?: Partial<ChangeRun>;
  readonly saved?: readonly ChangeRun[];
  // The approval mode the person saved: a run whose start names none takes it.
  readonly savedMode?: ApprovalMode;
}

// The server that the component tests talk to: it records each write with its send key, makes a
// run for each start, answers a stop and a plan's review, and reads the runs it holds. A test
// answers other writes in answers, keyed by method and path, and other reads in readAnswers,
// keyed by route.
export interface StandIn {
  readonly answers: Map<string, Answer>;
  readonly lineAnswer: { current: (words: string) => Promise<{ line: string }> };
  readonly linesAsked: LineAsked[];
  readonly readFault: { current: unknown };
  readonly readHold: { current: Promise<void> | undefined };
  readonly readAnswers: Map<string, ReadAnswer>;
  readonly reads: string[];
  readonly runs: Map<string, ChangeRun>;
  readonly search: Mock<typeof api.search>;
  readonly sent: Sent[];
  readonly streams: HeldStream[];
  readonly stopStandIn: () => void;
}

export function standInServer({
  approvalMode,
  asks = false,
  canAnswer = asks,
  canChange = true,
  capabilityAfter,
  hits = [],
  made = {},
  saved = [],
  savedMode = "ask",
}: StandInOptions = {}): StandIn {
  const runs = new Map<string, ChangeRun>(saved.map((run) => [run.id, run]));
  const sent: Sent[] = [];
  const readFault: { current: unknown } = { current: undefined };
  const readHold: { current: Promise<void> | undefined } = { current: undefined };
  const reads: string[] = [];
  const answers = new Map<string, Answer>([
    [
      "POST /api/v2/going-runs",
      (body) => {
        const id = `run-${runs.size + 1}`;
        const run = changeRun({
          id,
          ...made,
          level: levelOf(body),
          mode: modeOf(body, savedMode),
          words: wordsOf(body),
        });
        runs.set(id, run);
        return run;
      },
    ],
  ]);
  const answer = (method: string, path: string, body: unknown): unknown => {
    const given = answers.get(`${method} ${path}`);
    if (given !== undefined) {
      const answered = given(body);
      const reviewed = /^\/api\/v2\/going-runs\/([^/]+)\/plan-review$/u.exec(path)?.[1];
      const keep = (plan: unknown) => {
        const run = reviewed === undefined ? undefined : runs.get(reviewed);
        if (run !== undefined && plan !== null && typeof plan === "object") {
          runs.set(run.id, { ...run, plan: plan as ChangePlan });
        }
        return plan;
      };
      return answered instanceof Promise ? answered.then(keep) : keep(answered);
    }
    const stopped = /^\/api\/v2\/going-runs\/([^/]+)\/state$/u.exec(path)?.[1];
    const run = stopped === undefined ? undefined : runs.get(stopped);
    if (method === "PUT" && run !== undefined) {
      const replaced =
        body !== null && typeof body === "object" && Reflect.get(body, "reason") === "superseded";
      const ended = {
        ...run,
        state: "stopped" as const,
        stop_reason: replaced
          ? "SUPERSEDED: its person's next message replaced it"
          : "STOPPED: its person stopped it",
      };
      runs.set(run.id, ended);
      return ended;
    }
    const reviewed = /^\/api\/v2\/going-runs\/([^/]+)\/plan-review$/u.exec(path)?.[1];
    const waiting = reviewed === undefined ? undefined : runs.get(reviewed);
    if (method === "PUT" && waiting?.plan !== undefined && waiting.plan !== null) {
      const approved =
        body !== null && typeof body === "object" && Reflect.get(body, "decision") === "approve";
      const plan: ChangePlan = { ...waiting.plan, state: approved ? "approved" : "rejected" };
      runs.set(waiting.id, {
        ...waiting,
        plan,
        state: approved ? "queued" : "stopped",
        stop_reason: approved ? null : "PLAN_REJECTED: the person rejected the plan",
      });
      return plan;
    }
    throw new Error(`nothing answers ${method} ${path}`);
  };
  const realGet = api.get.bind(api) as (...args: unknown[]) => Promise<unknown>;
  const readAnswers = new Map<string, ReadAnswer>();
  const capability = {
    answer: { configured: asks, model: asks ? "answer-model" : "" },
    can_answer: canAnswer,
    can_change: canChange,
    model_configured: false,
  };
  const linesAsked: LineAsked[] = [];
  const lineAnswer: {
    current: (words: string) => Promise<{ line: string; decided: boolean; file_second?: boolean }>;
  } = {
    current: (words) => Promise.resolve(standInLine(words)),
  };
  const search = spyOn(api, "search").mockResolvedValue(searchAnswer([...hits]));
  const spies = [
    search,
    spyOn(api, "getGoingCapability").mockImplementation(() =>
      capabilityAfter === undefined
        ? Promise.resolve(capability)
        : capabilityAfter.then(() => capability)
    ),
    spyOn(api, "getNewIssueSettings").mockResolvedValue({ label: "", session: "" }),
    spyOn(api, "getApprovalMode").mockImplementation(
      approvalMode ?? (() => Promise.resolve({ mode: savedMode }))
    ),
    spyOn(api, "nameGoingLine").mockImplementation((async (input: {
      readonly context: unknown;
      readonly words: string;
    }) => {
      linesAsked.push({ context: input.context, words: input.words });
      return lineAnswer.current(input.words);
    }) as typeof api.nameGoingLine),
    spyOn(api, "send").mockImplementation((async (
      request: WriteRequest,
      bounds?: { readonly key?: string }
    ) => {
      sent.push({
        body: request.body,
        key: bounds?.key,
        method: request.method,
        path: request.path,
      });
      return answer(request.method, request.path, request.body);
    }) as typeof api.send),
    spyOn(api, "get").mockImplementation(((
      pattern: string,
      params: { readonly id?: string },
      ...rest: unknown[]
    ) => {
      const given = readAnswers.get(pattern);
      if (given !== undefined) {
        try {
          return Promise.resolve(given(params, rest[0]));
        } catch (error) {
          return Promise.reject(error);
        }
      }
      if (pattern !== RUN_ROUTE) return realGet(pattern, params, ...rest);
      reads.push(params.id ?? "");
      if (readFault.current !== undefined) return Promise.reject(readFault.current);
      const answerRead = () => {
        const run = runs.get(params.id ?? "");
        return run === undefined
          ? Promise.reject(runGone())
          : Promise.resolve(structuredClone(run));
      };
      return readHold.current === undefined ? answerRead() : readHold.current.then(answerRead);
    }) as typeof api.get),
  ];
  const held = holdStreams();
  return {
    answers,
    lineAnswer,
    linesAsked,
    readAnswers,
    readFault,
    readHold,
    reads,
    runs,
    search,
    sent,
    stopStandIn: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
    },
    streams: held.reads,
  };
}

export function openBar(options: StandInOptions = {}): Bar {
  const server = standInServer(options);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  const signIn = (login: string) =>
    queryClient.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login });
  signIn(ASKER);
  const onClose = jest.fn(() => {});
  const palette = (path = PAGE) =>
    render(
      <MemoryRouter initialEntries={[path]}>
        <QueryClientProvider client={queryClient}>
          <KeymapProvider>
            <SearchPalette onClose={onClose} open />
          </KeymapProvider>
        </QueryClientProvider>
      </MemoryRouter>
    );
  let view = palette();
  return {
    ...server,
    onClose,
    readAll: async () => {
      await act(async () => refreshQueries(queryClient));
      await tick(MIN_REFETCH_INTERVAL_MS + 200, 50);
    },
    reopen: ({ forgetReads = false, login, path }: Reopening = {}) => {
      view.unmount();
      if (forgetReads) queryClient.removeQueries({ queryKey: ["going-run"] });
      if (login !== undefined) signIn(login);
      view = palette(path);
    },
    restore: () => {
      server.stopStandIn();
      view.unmount();
      queryClient.clear();
    },
    searchAgain: async (found) => {
      server.search.mockResolvedValue(searchAnswer([...found]));
      await act(async () => {
        await queryClient.invalidateQueries({ queryKey: ["search"] });
      });
      await flush();
    },
    user: userOnFakeClock(),
  };
}

// Lets the page take what came in: 200 ms on the fake clock, or a short wait on the real one.
export async function flush(): Promise<void> {
  if (jest.isFakeTimers()) {
    await tick(200, 10);
    return;
  }
  await act(async () => {
    await new Promise((settled) => setTimeout(settled, 30));
  });
}

const BOX_NAMES = /^(Search|Ask a follow-up|Say what to change|Answer)$/u;

export function box(): HTMLTextAreaElement {
  const found = screen.getByRole("combobox", { name: BOX_NAMES });
  if (!(found instanceof HTMLTextAreaElement)) throw new Error("the search box is not a textarea");
  return found;
}

export function runView(): HTMLElement {
  return screen.getByTestId("plan-run");
}

export function statusNow(): HTMLElement {
  const found = within(runView())
    .getAllByRole("status")
    .find((one) => one.closest("[data-plan-earlier]") === null);
  if (found === undefined) throw new Error("the turn now has no status");
  return found;
}

function sentTo(server: StandIn, method: string, path: string): readonly Sent[] {
  return server.sent.filter((one) => one.method === method && one.path === path);
}

// The body of each write of the method to the path.
export function writes(server: StandIn, method: string, path: string): readonly unknown[] {
  return sentTo(server, method, path).map((one) => one.body);
}

export function runOf(bar: StandIn, id: string): ChangeRun {
  const run = bar.runs.get(id);
  if (run === undefined) throw new Error(`no run ${id}`);
  return run;
}

let eventId = 0;

// Sends the event to each reader of the run's events that is still open, as the server does: a
// reader that the page closed takes nothing.
export async function give(bar: StandIn, run: string, name: string, data: unknown): Promise<void> {
  const readers = bar.streams.filter((one) => one.path === `/api/v2/going-runs/${run}/events`);
  if (readers.length === 0) throw new Error(`no stream reads ${run}`);
  eventId += 1;
  const frame = `id: ${eventId}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
  let given = 0;
  await act(async () => {
    for (const reader of readers) {
      try {
        reader.give(frame);
        given += 1;
      } catch {
        // The page closed this reader.
      }
    }
  });
  if (given === 0) throw new Error(`no open stream reads ${run}`);
  await flush();
}

export async function typeWords(bar: Bar, words: string): Promise<void> {
  await bar.user.click(box());
  await bar.user.paste(words);
  await tick(600, 50);
}

export async function startRun(bar: Bar, words = ASKED): Promise<void> {
  await typeWords(bar, words);
  await bar.user.keyboard("{Enter}");
  await flush();
}

export async function showPlan(bar: Bar, plan: ChangePlan, run = "run-1"): Promise<void> {
  bar.runs.set(run, { ...runOf(bar, run), plan, state: "waiting" });
  await give(bar, run, "plan", { plan: plan.plan, state: plan.state });
}

export async function planSeen(bar: Bar, plan = changePlan(threeRows)): Promise<void> {
  await startRun(bar);
  await showPlan(bar, plan);
  await tick(700, 100);
}

export function ticks(): HTMLElement[] {
  const plan = runView().querySelector<HTMLElement>("[data-plan-now]");
  if (plan === null) throw new Error("no plan is shown now");
  return within(plan).getAllByRole("checkbox");
}

export function planRowElement(row: number): HTMLElement {
  const found = runView().querySelector<HTMLElement>(`[data-plan-row="${row}"]`);
  if (found === null) throw new Error(`no plan row ${row}`);
  return found;
}

export async function focusOn(target: HTMLElement | undefined): Promise<void> {
  await act(async () => target?.focus());
}

export async function pressRepeatedEnter(target: HTMLElement): Promise<void> {
  await act(async () => {
    target.dispatchEvent(
      new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "Enter", repeat: true })
    );
  });
  await flush();
}

// The line of each start the server was sent.
export function runsStarted(server: StandIn): readonly unknown[] {
  return startsSent(server).map((body) =>
    typeof body === "object" && body !== null ? Reflect.get(body, "line") : ""
  );
}

export function planFoot(): HTMLElement {
  const found = runView().querySelector<HTMLElement>("[data-plan-foot]");
  if (found === null) throw new Error("the plan has no foot");
  return found;
}

export const comment = callRow(
  0,
  "POST",
  "/api/v2/issues/DEMO-15/comments",
  [
    { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-15" },
    {
      editable: true,
      in: "body",
      label: "comment",
      name: "body",
      type: "string",
      value: "Keep the handle in view.",
    },
  ],
  { issue: "DEMO-15", says: "Comment on: issue DEMO-15; comment Keep the handle in view." }
);

export const message = callRow(
  1,
  "POST",
  "/api/v2/issues/DEMO-15/messages",
  [
    { editable: false, in: "path", label: "issue", name: "key", type: "string", value: "DEMO-15" },
    {
      editable: true,
      in: "body",
      label: "message",
      name: "body",
      type: "string",
      value: "Put the back-link first.",
    },
  ],
  {
    issue: "DEMO-15",
    says: "Message on: issue DEMO-15; message Put the back-link first.",
    undoable: false,
  }
);

// The page the panel's tests open, and another page to move to.
export const SHELL_PAGE = "/issues/DEMO-1";

export const OTHER_PAGE = "/issues/DEMO-7";

export interface Shell extends StandIn {
  readonly onBarClose: () => void;
  readonly restore: () => void;
  readonly signIn: () => void;
  readonly user: UserEvent;
}

function ShellPage(): ReactNode {
  const location = useLocation();
  return (
    <main data-testid="page" id="main-content">
      <h1>{location.pathname}</h1>
      <input aria-label="A field on the page" />
    </main>
  );
}

function ShellView({
  bar,
  onBarClose,
}: {
  readonly bar: boolean;
  readonly onBarClose: () => void;
}): ReactNode {
  const [barOpen, setBarOpen] = useState(bar);
  return (
    <>
      <Routes>
        <Route element={<ShellPage />} path="*" />
      </Routes>
      <Link to={OTHER_PAGE}>Another page</Link>
      <button onClick={() => setBarOpen(true)} type="button">
        Open the bar
      </button>
      <SearchPalette
        onClose={() => {
          setBarOpen(false);
          onBarClose();
        }}
        open={barOpen}
      />
      {usePanelOpen() ? <SidePanel /> : null}
      <GoingOnPage barOpen={barOpen} onOpen={() => setBarOpen(true)} />
    </>
  );
}

// The page with the bar, the side panel and the page's own run parts, on the same stand-in server.
export function openShell({
  asks = true,
  bar = true,
  canChange = true,
  path = SHELL_PAGE,
  saved = [],
  savedMode = "ask",
  signedIn = true,
  tab = new Map(),
}: {
  readonly asks?: boolean;
  readonly bar?: boolean;
  readonly canChange?: boolean;
  readonly path?: string;
  readonly saved?: readonly ChangeRun[];
  readonly savedMode?: ApprovalMode;
  readonly signedIn?: boolean;
  readonly tab?: ReadonlyMap<string, string>;
} = {}): Shell {
  resetPanel();
  for (const [key, value] of tab) window.sessionStorage.setItem(key, value);
  const server = standInServer({
    asks,
    canChange,
    made: { issues: ["DEMO-7", "DEMO-10"], line: "ask" },
    saved,
    savedMode,
  });
  const pageReads = [
    spyOn(api, "getIssue").mockRejectedValue(
      new ApiError(404, { code: "ISSUE_NOT_FOUND", error: "no such issue" })
    ),
    spyOn(api, "getIssueSummary").mockImplementation((key: string) =>
      Promise.resolve({
        key,
        project: "DEMO",
        status: "in_progress",
        title: `The issue ${key}`,
      } as Awaited<ReturnType<typeof api.getIssueSummary>>)
    ),
  ];
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  const signedInAs = { event_head: "0", kind: "user" as const, login: ASKER };
  if (signedIn) queryClient.setQueryData(whoAmIQuery().queryKey, signedInAs);
  const heldWho = signedIn
    ? undefined
    : spyOn(api, "whoAmI").mockImplementation(() => new Promise(() => undefined));
  const onBarClose = jest.fn(() => {});
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <ShellView bar={bar} onBarClose={onBarClose} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...server,
    onBarClose,
    restore: () => {
      server.stopStandIn();
      for (const spy of pageReads) spy.mockRestore();
      heldWho?.mockRestore();
      view.unmount();
      queryClient.clear();
      resetPanel();
      resetKeptRun();
    },
    signIn: () => act(() => void queryClient.setQueryData(whoAmIQuery().queryKey, signedInAs)),
    user: userOnFakeClock(),
  };
}

export function panel(): HTMLElement {
  return screen.getByTestId("going-side-panel");
}

export function panelBox(): HTMLTextAreaElement {
  const found = screen.getByRole("textbox", { name: "Ask the command bar" });
  if (!(found instanceof HTMLTextAreaElement)) throw new Error("the panel box is not a textarea");
  return found;
}

export function searchBox(): HTMLTextAreaElement {
  const found = screen.getByRole("combobox", { name: "Search" });
  if (!(found instanceof HTMLTextAreaElement)) throw new Error("the search box is not a textarea");
  return found;
}

export async function typeInBar(shell: Shell, words: string): Promise<void> {
  await shell.user.click(searchBox());
  await shell.user.paste(words);
  await tick(600, 50);
}

export async function answered(server: StandIn, run: string, text: string): Promise<void> {
  await give(server, run, "reply", { text });
  // The server keeps the reply with the run, so a later read of the run shows it.
  server.runs.set(run, {
    ...runOf(server, run),
    finished_at: "2026-12-28T20:00:10Z",
    reply: text,
    state: "done",
  });
  await give(server, run, "end", { reason: "", state: "done" });
}

export async function planned(server: StandIn, run: string, plan: ChangePlan): Promise<void> {
  server.runs.set(run, { ...runOf(server, run), plan, state: "waiting" });
  await give(server, run, "plan", { plan: plan.plan, state: plan.state });
  await tick(700, 100);
}

// The body of each start the server was sent.
export function startsSent(server: StandIn): readonly unknown[] {
  return writes(server, "POST", "/api/v2/going-runs");
}

// The send key of each start the server was sent.
export function startKeys(server: StandIn): readonly (string | undefined)[] {
  return sentTo(server, "POST", "/api/v2/going-runs").map((one) => one.key);
}
