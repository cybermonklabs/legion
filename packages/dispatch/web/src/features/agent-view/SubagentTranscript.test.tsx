import { afterEach, beforeAll, beforeEach, describe, expect, spyOn, test } from "bun:test";
import type { AgentStreamFrame, AgentStreamSubagent } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, type NavigateFunction, useNavigate } from "react-router-dom";

import {
  type FakeLiveSocket,
  type FakeLiveSockets,
  installFakeLiveSockets,
} from "../../__tests__/live-socket-harness";
import { answerRegistry } from "../../__tests__/registry-states";
import { answerAgentStates } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import type { Agent } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { AgentConversationPage } from "./AgentConversationPage";
import { liveViewsOf } from "./live-views";

const SESSION = "01a0e090-4848-7473-acc5-fc96e6a646d3";
const CURSOR = "child.AAAAAAAAAAAAAAAAAAAAAA";
const EARLIER = `${CURSOR}.older`;

const agent: Agent = {
  capabilities: ["aside", "btw", "steer"],
  dir: "/workspaces/planner",
  host: "planner-host",
  last_activity: null,
  last_seen: Date.now(),
  machine_id: "planner-host",
  open_asks: 0,
  roles: [],
  session_id: SESSION,
  state: "live",
  title: "Planner",
};

interface PageAnswer {
  readonly earlier?: string;
  readonly frames: AgentStreamFrame[];
  readonly kind: "history";
  readonly session_id: string;
  readonly v: number;
}

function said(id: string, role: "user" | "assistant", text: string, at: number): AgentStreamFrame {
  return {
    kind: "message",
    message: { at, id, parts: [{ text, type: "text" }], role, streaming: false },
    seq: 1,
    v: 1,
  };
}

const PARENT_TURN = said("a-parent", "assistant", "I asked a scout to map the relay.", 500);
const CHILD_PROMPT = said("u-child", "user", "Map the relay", 1_000);
const CHILD_ANSWER = said("a-child", "assistant", "The relay passes pages through.", 2_000);
const CHILD_LATER = said("a-child-2", "assistant", "It checks the session id too.", 3_000);
const CHILD_OLDER = said("a-child-0", "assistant", "Reading the relay's tests first.", 900);

function scout(fields: Partial<AgentStreamSubagent> = {}): AgentStreamSubagent {
  return {
    agent: "task",
    id: "Scout",
    state: "running",
    title: "Map the relay",
    transcriptCursor: CURSOR,
    ...fields,
  };
}

function subagents(seq: number, ...rows: AgentStreamSubagent[]): AgentStreamFrame {
  return { kind: "subagents", seq, subagents: rows, v: 1 };
}

function page(frames: AgentStreamFrame[], earlier?: string): PageAnswer {
  return {
    frames,
    kind: "history",
    session_id: SESSION,
    v: 1,
    ...(earlier === undefined ? {} : { earlier }),
  };
}

const spies: { mockRestore: () => void }[] = [];
const clients: QueryClient[] = [];
let sockets: FakeLiveSockets;
let navigate: NavigateFunction | undefined;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  sockets = installFakeLiveSockets();
});

afterEach(() => {
  cleanup();
  for (const spy of spies.splice(0)) spy.mockRestore();
  for (const client of clients.splice(0)) {
    liveViewsOf(client).signOut("sami");
    liveSocketFor(client).close();
  }
  sockets.restore();
  navigate = undefined;
});

function Navigation(): null {
  navigate = useNavigate();
  return null;
}

function subscription(socket: FakeLiveSocket): string {
  const sent = socket
    .subscribes()
    .filter((frame) => frame.view.kind === "agent")
    .at(-1);
  if (sent === undefined) throw new Error("no live view was subscribed");
  return sent.sub;
}

function openLiveView(read: (before: string) => PageAnswer | Promise<PageAnswer>) {
  const { listAgentStates, listAgents } = answerRegistry([agent]);
  const history = spyOn(api, "getAgentStreamHistory").mockImplementation(async (_session, before) =>
    read(before)
  );
  spies.push(
    spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "sami" }),
    listAgents,
    listAgentStates,
    spyOn(api, "listAgentMessages").mockResolvedValue([]),
    spyOn(api, "getMyAgentState").mockResolvedValue({}),
    spyOn(api, "listIssues").mockResolvedValue([]),
    spyOn(api, "listProjects").mockResolvedValue([]),
    answerAgentStates().mockResolvedValue({ unread_replies: 0 }),
    history
  );
  const client = new QueryClient({
    defaultOptions: { queries: { gcTime: 0, retry: false, staleTime: 0 } },
  });
  clients.push(client);
  render(
    <MemoryRouter initialEntries={["/agents", `/agents/${SESSION}/live`]} initialIndex={1}>
      <QueryClientProvider client={client}>
        <Navigation />
        <AgentConversationPage front sessionId={SESSION} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const socket = sockets.latest();
  act(() => socket.open());
  act(() => {
    const sub = subscription(socket);
    socket.receive({ type: "agent", sub, event: "responder", data: { responding: true, v: 1 } });
    socket.receive({
      type: "agent",
      sub,
      event: "replay",
      data: { earlier: null, frames: [PARENT_TURN], session_id: SESSION, v: 1 },
    });
  });
  const frame = (next: AgentStreamFrame) =>
    act(() =>
      socket.receive({ type: "agent", sub: subscription(socket), event: "frame", data: next })
    );
  const reads = () => history.mock.calls.map((call) => call[1]);
  return { frame, reads };
}

async function openFromPill(title: string | RegExp): Promise<HTMLElement> {
  await userEvent.click(await screen.findByRole("button", { name: /subagent/u }));
  const list = await screen.findByRole("dialog", { name: "Subagents" });
  await userEvent.click(within(list).getByRole("button", { name: title }));
  return screen.findByRole("region", { name: /Transcript of Map the relay/u });
}

function rows(where: HTMLElement): string[] {
  return [...where.querySelectorAll("[data-message-id]")].map((row) => row.textContent ?? "");
}

describe("a subagent's transcript", () => {
  test("pressing a subagent opens its own rows read-only in place of the parent's, and the way back shows the parent's thread as it was", async () => {
    const view = openLiveView((before) =>
      before === CURSOR ? page([CHILD_PROMPT, CHILD_ANSWER]) : page([])
    );
    view.frame(subagents(1, scout()));
    const parentThread = await screen.findByTestId("agent-thread");
    expect(
      await within(parentThread).findByText("I asked a scout to map the relay.")
    ).toBeVisible();

    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    expect(view.reads()).toEqual([CURSOR]);
    expect(rows(child)).toEqual(["PlannerMap the relay", "The relay passes pages through."]);
    expect(within(child).getByTestId("agent-subagent-bar")).toHaveTextContent(
      /Planner.*Map the relay.*task.*running/u
    );
    expect(within(child).getByTestId("agent-read-only")).toHaveTextContent(
      "Read-only: Map the relay's own session"
    );
    expect(screen.queryByRole("textbox")).toBeNull();
    expect(screen.queryByRole("combobox", { name: "Delivery mode" })).toBeNull();
    expect(screen.getByTestId("agent-composer-footer").closest("[inert]")).not.toBeNull();

    await userEvent.click(within(child).getByRole("button", { name: /Planner/u }));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of Map the relay/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-thread")).toBe(parentThread);
    expect(within(parentThread).getByText("I asked a scout to map the relay.")).toBeVisible();
    expect(screen.getByRole("textbox")).toBeVisible();
    expect(screen.getByRole("combobox", { name: "Delivery mode" })).toBeVisible();
    expect(screen.getByTestId("agent-composer-footer").closest("[inert]")).toBeNull();
  });

  test("Escape and the browser's Back each go back to the parent", async () => {
    const view = openLiveView(() => page([CHILD_PROMPT, CHILD_ANSWER]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    await waitFor(() => expect(child).toContainElement(document.activeElement as HTMLElement));
    await userEvent.keyboard("{Escape}");
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-composer-footer")).toHaveFocus();

    await openFromPill(/Map the relay/u);
    act(() => navigate?.(-1));
    await waitFor(() =>
      expect(screen.queryByRole("region", { name: /Transcript of/u })).toBeNull()
    );
    expect(screen.getByTestId("agent-thread")).toBeVisible();
    expect(screen.getByRole("textbox")).toBeVisible();
  });

  test("while the subagent runs, each change of its entry reads its newest page again, and its end reads it once more", async () => {
    let answered = [CHILD_PROMPT, CHILD_ANSWER];
    const view = openLiveView(() => page(answered));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");

    answered = [CHILD_PROMPT, CHILD_ANSWER, CHILD_LATER];
    view.frame(subagents(2, scout({ activity: "read relay.go", toolCount: 1 })));
    await within(child).findByText("It checks the session id too.");
    expect(rows(child)).toHaveLength(3);

    view.frame(subagents(3, scout({ state: "completed", toolCount: 1 })));
    await waitFor(() => expect(view.reads()).toEqual([CURSOR, CURSOR, CURSOR]));
    expect(within(child).getByTestId("agent-subagent-bar")).toHaveTextContent(/done/u);
  });

  test("Load earlier turns reads the page before the subagent's newest one", async () => {
    const view = openLiveView((before) =>
      before === EARLIER ? page([CHILD_OLDER]) : page([CHILD_PROMPT, CHILD_ANSWER], EARLIER)
    );
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    await within(child).findByText("The relay passes pages through.");
    await userEvent.click(within(child).getByRole("button", { name: "Load earlier turns" }));
    await within(child).findByText("Reading the relay's tests first.");
    expect(view.reads()).toEqual([CURSOR, EARLIER]);
    expect(rows(child)[0]).toBe("Reading the relay's tests first.");
  });

  test("a subagent with no recorded turns says so in words, for one that runs and one that ended", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    expect(
      await within(child).findByText(/Nothing is recorded for this subagent yet/u)
    ).toBeVisible();
    view.frame(subagents(2, scout({ state: "completed" })));
    expect(await within(child).findByText("Nothing is recorded for this subagent.")).toBeVisible();
  });

  test("a read that gets no answer or fails says so in words, and Try again reads the page again", async () => {
    const answers: (() => PageAnswer)[] = [
      () => {
        throw new ApiError(409, { code: "AGENT_HISTORY_NO_ANSWER" });
      },
      () => {
        throw new ApiError(503, { code: "STREAM_UNAVAILABLE" });
      },
      () => page([CHILD_PROMPT, CHILD_ANSWER]),
    ];
    const view = openLiveView(() => (answers.shift() ?? answers.at(-1) ?? (() => page([])))());
    view.frame(subagents(1, scout()));
    const child = await openFromPill(/Map the relay/u);
    expect(
      await within(child).findByText("The session did not send this subagent's transcript.")
    ).toBeVisible();
    await userEvent.click(within(child).getByRole("button", { name: "Try again" }));
    expect(
      await within(child).findByText("Could not read this subagent's transcript.")
    ).toBeVisible();
    await userEvent.click(within(child).getByRole("button", { name: "Try again" }));
    await within(child).findByText("The relay passes pages through.");
    expect(within(child).queryByRole("button", { name: "Try again" })).toBeNull();
    expect(view.reads()).toEqual([CURSOR, CURSOR, CURSOR]);
  });

  test("a subagent whose session sends no cursor is a plain row, as before", async () => {
    const view = openLiveView(() => page([]));
    view.frame(subagents(1, scout({ transcriptCursor: undefined })));
    await userEvent.click(await screen.findByRole("button", { name: /subagent/u }));
    const list = await screen.findByRole("dialog", { name: "Subagents" });
    expect(within(list).getByTestId("agent-subagent")).toHaveTextContent("Map the relay");
    expect(within(list).queryByRole("button", { name: /Map the relay/u })).toBeNull();
    expect(view.reads()).toEqual([]);
  });
});
