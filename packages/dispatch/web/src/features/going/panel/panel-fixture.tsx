import { jest, spyOn } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen } from "@testing-library/react";
import type { UserEvent } from "@testing-library/user-event";
import { type ReactNode, StrictMode, useState } from "react";
import { Link, MemoryRouter, Route, Routes, useLocation } from "react-router-dom";

import { tick } from "../../../__tests__/fake-clock";
import { type HeldStream, holdStreams } from "../../../__tests__/held-streams";
import { userOnFakeClock } from "../../../__tests__/user";
import { ApiError, api, type WriteRequest } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import { SearchPalette } from "../../search/SearchPalette";
import { searchAnswer } from "../../search/search-fixture";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { changeRun } from "../plan-card/plan-fixture";
import type { ChangePlan, ChangeRun } from "../plan-card/run-api";
import { resetKeptRun } from "../plan-card/run-store";
import { resetPanel } from "./panel-store";
import { SidePanel } from "./SidePanel";

export const ASKER = "ana@example.com";

export const RUN_ROUTE = "/api/v2/going-runs/{id}";

export const PAGE = "/issues/DEMO-1";

export const OTHER_PAGE = "/issues/DEMO-7";

export interface Sent {
  readonly body: unknown;
  readonly method: string;
  readonly path: string;
}

export interface Shell {
  readonly onBarClose: () => void;
  readonly restore: () => void;
  readonly runs: Map<string, ChangeRun>;
  readonly sent: Sent[];
  /** While set, a start of a run answers only once this settles, and fails if it rejects. */
  readonly startHold: { current: Promise<void> | undefined };
  /** While set, a read of a run answers only once this settles, with the run as it is then. */
  readonly readHold: { current: Promise<void> | undefined };
  readonly streams: readonly HeldStream[];
  readonly user: UserEvent;
}

function wordsOf(body: unknown): string {
  const words = typeof body === "object" && body !== null ? Reflect.get(body, "words") : "";
  return typeof words === "string" ? words : "";
}

function Page(): ReactNode {
  const location = useLocation();
  return (
    <main data-testid="page" id="main-content">
      <h1>{location.pathname}</h1>
      <input aria-label="A field on the page" />
    </main>
  );
}

function Shell({ onBarClose }: { readonly onBarClose: () => void }): ReactNode {
  const [barOpen, setBarOpen] = useState(true);
  return (
    <>
      <Routes>
        <Route element={<Page />} path="*" />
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
      <SidePanel />
    </>
  );
}

export function openShell({
  asks = true,
  canChange = true,
  path = PAGE,
  strict = false,
}: {
  readonly asks?: boolean;
  readonly canChange?: boolean;
  readonly path?: string;
  /** Renders the page in React's StrictMode, which mounts each effect twice. */
  readonly strict?: boolean;
} = {}): Shell {
  const runs = new Map<string, ChangeRun>();
  const sent: Sent[] = [];
  const startHold: { current: Promise<void> | undefined } = { current: undefined };
  const readHold: { current: Promise<void> | undefined } = { current: undefined };
  const answer = (method: string, path: string, body: unknown): unknown => {
    if (method === "POST" && path === "/api/v2/going-runs") {
      const make = () => {
        const id = `run-${runs.size + 1}`;
        const made = changeRun({
          id,
          issues: ["DEMO-7", "DEMO-10"],
          line: "ask",
          words: wordsOf(body),
        });
        runs.set(id, made);
        return made;
      };
      return startHold.current === undefined ? make() : startHold.current.then(make);
    }
    const stopped = /^\/api\/v2\/going-runs\/([^/]+)\/state$/u.exec(path)?.[1];
    const run = stopped === undefined ? undefined : runs.get(stopped);
    if (method === "PUT" && run !== undefined) {
      const ended = { ...run, state: "stopped" as const, stop_reason: "STOPPED: its person" };
      runs.set(run.id, ended);
      return ended;
    }
    throw new Error(`nothing answers ${method} ${path}`);
  };
  const realGet = api.get.bind(api) as (...args: unknown[]) => Promise<unknown>;
  const capability = {
    answer: { configured: asks, model: asks ? "answer-model" : "" },
    can_answer: asks,
    can_change: canChange,
    model_configured: false,
  };
  const spies = [
    spyOn(api, "search").mockResolvedValue(searchAnswer([])),
    spyOn(api, "getGoingCapability").mockResolvedValue(capability),
    spyOn(api, "getNewIssueSettings").mockResolvedValue({ label: "", session: "" }),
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
    spyOn(api, "send").mockImplementation((async (request: WriteRequest) => {
      sent.push({ body: request.body, method: request.method, path: request.path });
      return answer(request.method, request.path, request.body);
    }) as typeof api.send),
    spyOn(api, "get").mockImplementation(((
      pattern: string,
      params: { readonly id?: string },
      ...rest: unknown[]
    ) => {
      if (pattern !== RUN_ROUTE) return realGet(pattern, params, ...rest);
      const read = () => {
        const run = runs.get(params.id ?? "");
        return run === undefined
          ? Promise.reject(new ApiError(404, { code: "RUN_NOT_FOUND", error: "no such run" }))
          : Promise.resolve(structuredClone(run));
      };
      return readHold.current === undefined ? read() : readHold.current.then(read);
    }) as typeof api.get),
  ];
  const held = holdStreams();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryDefaults(whoAmIQuery().queryKey, { staleTime: Number.POSITIVE_INFINITY });
  queryClient.setQueryData(whoAmIQuery().queryKey, {
    event_head: "0",
    kind: "user",
    login: ASKER,
  });
  const onBarClose = jest.fn(() => {});
  const page = (
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <KeymapProvider>
          <Shell onBarClose={onBarClose} />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  const view = render(strict ? <StrictMode>{page}</StrictMode> : page);
  return {
    onBarClose,
    restore: () => {
      for (const spy of spies) spy.mockRestore();
      held.readStream.mockRestore();
      view.unmount();
      queryClient.clear();
      resetPanel();
      resetKeptRun();
    },
    readHold,
    runs,
    sent,
    startHold,
    streams: held.reads,
    user: userOnFakeClock(),
  };
}

export async function flush(): Promise<void> {
  await tick(200, 10);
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

let eventId = 0;

export async function give(shell: Shell, run: string, name: string, data: unknown): Promise<void> {
  const stream = shell.streams
    .filter((one) => one.path === `/api/v2/going-runs/${run}/events`)
    .at(-1);
  if (stream === undefined) throw new Error(`no stream reads ${run}`);
  eventId += 1;
  await act(async () =>
    stream.give(`id: ${eventId}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`)
  );
  await flush();
}

/** Gives frames in one read of the stream, as a server's flush can carry them. */
export async function giveTogether(
  shell: Shell,
  run: string,
  frames: readonly (readonly [string, unknown])[]
): Promise<void> {
  const stream = shell.streams
    .filter((one) => one.path === `/api/v2/going-runs/${run}/events`)
    .at(-1);
  if (stream === undefined) throw new Error(`no stream reads ${run}`);
  const text = frames
    .map(([name, data]) => {
      eventId += 1;
      return `id: ${eventId}\nevent: ${name}\ndata: ${JSON.stringify(data)}\n\n`;
    })
    .join("");
  await act(async () => stream.give(text));
  await flush();
}

export async function answered(shell: Shell, run: string, text: string): Promise<void> {
  await give(shell, run, "reply", { text });
  shell.runs.set(run, {
    ...(shell.runs.get(run) as ChangeRun),
    finished_at: "2026-12-28T20:00:10Z",
    state: "done",
  });
  await give(shell, run, "end", { reason: "", state: "done" });
}

export async function planned(shell: Shell, run: string, plan: ChangePlan): Promise<void> {
  shell.runs.set(run, { ...(shell.runs.get(run) as ChangeRun), plan, state: "waiting" });
  await give(shell, run, "plan", { plan: plan.plan, state: plan.state });
  await tick(700, 100);
}

export function runsStarted(shell: Shell): readonly unknown[] {
  return shell.sent
    .filter((one) => one.method === "POST" && one.path === "/api/v2/going-runs")
    .map((one) => one.body);
}
