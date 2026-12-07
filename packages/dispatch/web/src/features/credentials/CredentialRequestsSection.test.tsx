import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { realClock, settle, tick } from "../../__tests__/fake-clock";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { errorFrame, serveListViews } from "../../__tests__/live-socket-harness";
import { answerRegistry } from "../../__tests__/registry-states";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, REQUEST_DEADLINE_MS } from "../../api/client";
import { liveSocketFor } from "../../api/live-socket";
import { DispatchQueryClient } from "../../api/query-client";
import type { CredentialPendingRow } from "../../api/types";
import { LIST_NOT_CURRENT } from "../../components/ListNotCurrent";
import { AgentRegistryViews } from "../refs/agent-registry";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { runningAgent } from "./agent-fixture";
import { CredentialRequestsSection } from "./CredentialRequestsSection";
import {
  type CredentialRequests,
  useCredentialRequests,
  useCredentialRequestsView,
} from "./pending";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

/** Whether this deployment serves the machine-code page, which every pending row reads
 *  (`useMachineCodePage`, GET /api/v1/credentials/capabilities): it serves none unless the test
 *  under way says it does. No row of this section reads `dispatch_sign_in`. */
let capabilities: Mock<typeof api.getCredentialCapabilities>;

beforeEach(() => {
  serveListViews();
  capabilities = spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  });
});
afterEach(() => capabilities.mockRestore());

function pendingSecretRow(overrides: Partial<CredentialPendingRow> = {}): CredentialPendingRow {
  return {
    dispatch_scopes: null,
    identifiers: ["ANTHROPIC_API_KEY"],
    kind: "agent_secret",
    reason: "",
    record_id: "req-1",
    requested_at: "2026-09-27T00:00:00Z",
    session: { enrollment: null, request: null },
    ...overrides,
  };
}

/** An expired secret request: its deadline passed two hours ago, before anybody decided it. It
 *  carries the broker's page, which an expired row must not link to. */
function expiredSecretRow(overrides: Partial<CredentialPendingRow> = {}): CredentialPendingRow {
  return pendingSecretRow({
    approve_url: "https://secrets.example.com/approve/req-9",
    expires_at: new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString(),
    identifiers: ["DEEL_API_KEY"],
    record_id: "req-9",
    state: "expired",
    ...overrides,
  });
}

/** The section over `credentials`, a list whose rows are current. */
function renderSection(
  credentials: Omit<CredentialRequests, "current">,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        <CredentialRequestsSection credentials={{ ...credentials, current: true }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// The machine row links to `/credentials/machine` only where this deployment serves that page,
// which the credential capabilities say (`useMachineCodePage`, GET
// /api/v1/credentials/capabilities), so the row's link is there once that answer is in.
test("renders every pending credential request, linking a secret row to its broker page and a machine row to /credentials/machine", async () => {
  const machineRow: CredentialPendingRow = {
    dispatch_scopes: null,
    identifiers: ["worker-7.example.com"],
    kind: "launcher_credential",
    reason: "",
    record_id: "req-2",
    requested_at: "2026-09-27T01:00:00Z",
    session: { enrollment: null, request: null },
  };
  capabilities.mockResolvedValue({ dispatch_sign_in: false, machine_code_page: true });
  renderSection({
    requests: [
      pendingSecretRow({ approve_url: "https://secrets.example.com/approve/req-1" }),
      machineRow,
    ],
    status: "listed",
  });

  expect(screen.getByText("Secret request")).toBeDefined();
  expect(screen.getByText("Machine login")).toBeDefined();
  expect(screen.getByText("ANTHROPIC_API_KEY")).toBeDefined();
  expect(screen.getByText("worker-7.example.com")).toBeDefined();
  const secret = screen.getByRole("link", { name: /Secret request.*ANTHROPIC_API_KEY/s });
  expect(secret).toHaveAttribute("href", "https://secrets.example.com/approve/req-1");
  expect(secret.getAttribute("target")).toBeNull();
  const machine = await screen.findByRole("link", {
    name: /Machine login.*worker-7\.example\.com/s,
  });
  expect(machine).toHaveAttribute("href", "/credentials/machine");
  expect(screen.getAllByText("No session named.")).toHaveLength(2);
});

// A pending Dispatch sign-in is decided on the same page as a machine login, but it is no machine
// login: its row says what it is and the scopes it asks for, in the words Settings uses for them,
// a word this build does not know as itself. A sign-in that asks for none says so. A sign-in names
// no session, so under its line it shows the reason it gave, or that it gave none, never "No
// session named.".
test("a pending Dispatch sign-in's row names it, the scopes it asks for and its reason", async () => {
  capabilities.mockResolvedValue({ dispatch_sign_in: true, machine_code_page: true });
  renderSection({
    requests: [
      {
        dispatch_scopes: ["person"],
        identifiers: ["worker-7.example.com"],
        kind: "launcher_credential",
        reason: "the release tool",
        record_id: "req-2",
        requested_at: "2026-09-27T01:00:00Z",
        session: { enrollment: null, request: null },
      },
      {
        dispatch_scopes: [],
        identifiers: ["worker-8.example.com"],
        kind: "launcher_credential",
        reason: "",
        record_id: "req-3",
        requested_at: "2026-09-27T01:00:00Z",
        session: { enrollment: null, request: null },
      },
      {
        dispatch_scopes: ["person", "triage"],
        identifiers: ["worker-9.example.com"],
        kind: "launcher_credential",
        reason: "",
        record_id: "req-4",
        requested_at: "2026-09-27T01:00:00Z",
        session: { enrollment: null, request: null },
      },
    ],
    status: "listed",
  });

  const person = await screen.findByRole("link", {
    name: /Dispatch sign-in.*worker-7\.example\.com.*asks for Act as you/s,
  });
  expect(person).toHaveAttribute("href", "/credentials/machine");
  expect(
    screen.getByRole("link", {
      name: /Dispatch sign-in.*worker-8\.example\.com.*asks for no scope/s,
    })
  ).toBeDefined();
  expect(
    screen.getByRole("link", {
      name: /Dispatch sign-in.*worker-9\.example\.com.*asks for Act as you, triage/s,
    })
  ).toBeDefined();
  expect(screen.queryByText("Machine login")).toBeNull();
  expect(screen.getByText("the release tool")).toBeDefined();
  expect(screen.getAllByText("It gives no reason.")).toHaveLength(2);
  expect(screen.queryByText("No session named.")).toBeNull();
});

// A broker older than its own approval page names none, and an approve_url that is not an
// absolute http(s) URL is no page to send anyone to: either row reads as the same summary with
// no link, since Dispatch decides no secret request of its own any more.
test("a secret row with no usable approve_url renders its summary with no link", () => {
  for (const approve_url of [undefined, "javascript:alert(1)", "/approve/req-1"]) {
    const view = renderSection({ requests: [pendingSecretRow({ approve_url })], status: "listed" });
    expect(screen.getByText("ANTHROPIC_API_KEY")).toBeDefined();
    expect(
      screen.queryByRole("link", { name: /Secret request.*ANTHROPIC_API_KEY/s })
    ).not.toBeInTheDocument();
    view.unmount();
  }
});

// A row an older broker sends carries no `state`, and a newer broker's pending row says
// `pending`: either is a pending request, a link to where it is decided, with no mark and nothing
// to dismiss.
test("a row with no state, or a pending one, links to its broker page with no mark and no Dismiss", () => {
  for (const state of [undefined, "pending"] as const) {
    const view = renderSection({
      requests: [
        pendingSecretRow({ approve_url: "https://secrets.example.com/approve/req-1", state }),
      ],
      status: "listed",
    });
    expect(
      screen.getByRole("link", { name: /Secret request.*ANTHROPIC_API_KEY/s })
    ).toHaveAttribute("href", "https://secrets.example.com/approve/req-1");
    expect(screen.queryByText("Expired")).not.toBeInTheDocument();
    expect(screen.queryByText(/^Its deadline passed/)).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /^Dismiss/ })).not.toBeInTheDocument();
    view.unmount();
  }
});

// INFRA-3921: a request whose deadline passed before anybody decided it stays listed until
// somebody dismisses it, and every decision of it is refused. So neither kind links to where a
// pending one is decided - not the broker's page, not the machine-code page, which this
// deployment serves, as the pending machine row's link shows - and each is marked, says when its
// deadline passed and offers Dismiss, under a name that says which row it dismisses.
test("an expired row of either kind is marked, says when its deadline passed, links nowhere and offers Dismiss", async () => {
  const deadline = new Date(Date.now() - 2 * 60 * 60 * 1000).toISOString();
  const machineRow = (
    identifier: string,
    overrides: Partial<CredentialPendingRow> = {}
  ): CredentialPendingRow => ({
    dispatch_scopes: null,
    identifiers: [identifier],
    kind: "launcher_credential",
    reason: "",
    record_id: `machine-${identifier}`,
    requested_at: "2026-09-27T01:00:00Z",
    session: { enrollment: null, request: null },
    ...overrides,
  });
  capabilities.mockResolvedValue({ dispatch_sign_in: false, machine_code_page: true });
  renderSection({
    requests: [
      machineRow("worker-8.example.com"),
      expiredSecretRow({ expires_at: deadline }),
      machineRow("worker-7.example.com", { expires_at: deadline, state: "expired" }),
    ],
    status: "listed",
  });

  const pendingMachine = await screen.findByRole("link", {
    name: /Machine login.*worker-8\.example\.com/s,
  });
  expect(pendingMachine).toHaveAttribute("href", "/credentials/machine");
  expect(within(pendingMachine.closest("li") as HTMLElement).queryByRole("button")).toBeNull();
  expect(document.querySelector('a[href="https://secrets.example.com/approve/req-9"]')).toBeNull();

  for (const [identifier, name] of [
    ["DEEL_API_KEY", "Dismiss expired secret request DEEL_API_KEY"],
    ["worker-7.example.com", "Dismiss expired machine login worker-7.example.com"],
  ] as const) {
    const row = screen.getByText(identifier).closest("li") as HTMLElement;
    expect(within(row).getByText("Expired")).toBeDefined();
    expect(within(row).queryByRole("link")).toBeNull();
    expect(within(row).getByRole("button", { name })).toHaveTextContent("Dismiss");
    const time = row.querySelector(`time[datetime="${deadline}"]`);
    expect(time).not.toBeNull();
    expect(within(row).getByText(/^Its deadline passed/).textContent).toBe(
      `Its deadline passed ${time?.textContent}`
    );
    expect(within(row).getByText("No session named.")).toBeDefined();
  }
});

// A broker that names no deadline for an expired row still marks it expired: the line then says
// only that the deadline passed.
test("an expired row with no deadline says only that its deadline passed", () => {
  renderSection({ requests: [expiredSecretRow({ expires_at: undefined })], status: "listed" });
  const line = screen.getByText(/^Its deadline passed/);
  expect(line.textContent).toBe("Its deadline passed");
  expect(line.querySelector("time")).toBeNull();
});

test("Dismiss on an expired row sends that record's dismissal and reads nothing", async () => {
  const user = userEvent.setup();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockResolvedValue(undefined);
  const getPending = spyOn(api, "getCredentialPending");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(client, "invalidateQueries");
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    await user.click(
      screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
    );
    await waitFor(() => expect(dismiss.mock.calls).toEqual([["req-9", keyedAttempt]]));
    await act(async () => {
      await settle();
    });
    expect(invalidate).not.toHaveBeenCalled();
    expect(getPending).not.toHaveBeenCalled();
  } finally {
    dismiss.mockRestore();
    getPending.mockRestore();
  }
});

/** The section over the list it reads itself, as the Inbox draws it (`useCredentialRequests`),
 *  with the credential requests' view held as the shell holds it on every signed-in page. */
function ListedSection(): ReactNode {
  useCredentialRequestsView();
  return <CredentialRequestsSection credentials={useCredentialRequests()} />;
}

function renderListedSection(client: QueryClient) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ListedSection />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

// Dismiss is held (`aria-disabled`), never disabled, from its press until the frame of the
// credential requests' view that takes the row away: the dismissal's answer alone does not let it
// go, and neither does a frame that leaves the row, so it keeps the focus and the press is still
// the cause of the row's going (`causedByReader`). Dispatch's view reads the broker at once after
// the dismissal, so the page reads nothing itself.
test("Dismiss holds until the frame that removes the row, and sends no read", async () => {
  const user = userEvent.setup();
  const views = serveListViews();
  const other = expiredSecretRow({ identifiers: ["OTHER_KEY"], record_id: "req-8" });
  views.credentials.serve([expiredSecretRow(), other]);
  const dismiss = spyOn(api, "dismissCredentialRequest").mockResolvedValue(undefined);
  const getPending = spyOn(api, "getCredentialPending");
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(client, "invalidateQueries");
  const view = renderListedSection(client);
  try {
    const name = "Dismiss expired secret request DEEL_API_KEY";
    const button = await screen.findByRole("button", { name });
    await user.click(button);
    await waitFor(() => expect(dismiss.mock.calls).toEqual([["req-9", keyedAttempt]]));
    await act(async () => {
      await settle();
    });
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).not.toBeDisabled();
    expect(button).toHaveFocus();

    // A frame that changes another row leaves the dismissed one, and Dismiss stays held.
    await views.credentials.send([expiredSecretRow(), { ...other, reason: "still wanted" }]);
    expect(button).toHaveAttribute("aria-disabled", "true");

    // The frame that takes the row away lets the press go with it.
    await views.credentials.send([other]);
    await waitFor(() => expect(screen.queryByRole("button", { name })).toBeNull());
    expect(dismiss).toHaveBeenCalledTimes(1);
    expect(getPending).not.toHaveBeenCalled();
    expect(invalidate).not.toHaveBeenCalledWith({ queryKey: ["credential-pending"] });
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    views.restore();
    dismiss.mockRestore();
    getPending.mockRestore();
  }
});

// The broker's refusal is shown under the row it names. The page reads nothing: the view reads
// the broker on its own, and its next frame says what the broker holds.
test("a refused dismissal shows the broker's message and reads nothing", async () => {
  const user = userEvent.setup();
  const refusal = "only an approver of this request may dismiss it";
  const dismiss = spyOn(api, "dismissCredentialRequest").mockRejectedValue(
    new ApiError(403, { code: "NOT_APPROVER", error: refusal })
  );
  const getPending = spyOn(api, "getCredentialPending");
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(client, "invalidateQueries");
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    await user.click(
      screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
    );
    const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
    expect(await within(row).findByText(refusal)).toBeDefined();
    expect(invalidate).not.toHaveBeenCalled();
    expect(getPending).not.toHaveBeenCalled();
  } finally {
    dismiss.mockRestore();
    getPending.mockRestore();
  }
});

// A dismissal the reader stopped may have been made: the row says so, and that Dismiss is a press
// of its own, rather than that the dismissal failed.
test("a dismissal the reader stopped says it may have been made, not that it failed", async () => {
  const dismiss = spyOn(api, "dismissCredentialRequest").mockRejectedValue(
    new NetworkError("/api/v1/credentials/requests/req-9/dismiss", new TypeError("Failed to fetch"))
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  jest.useFakeTimers();
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    const user = userOnFakeClock();
    await user.click(
      screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
    );
    await stopTheLateWrite(client);
    const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
    expect(
      within(row).getByText(
        stoppedWriteNote("the dismissal of this request", "made", {
          anew: "Pressing Dismiss again sends a new dismissal.",
        })
      )
    ).toBeDefined();
    expect(within(row).queryByText("Could not dismiss this request.")).toBeNull();
  } finally {
    realClock();
    dismiss.mockRestore();
  }
});

// A frame of the view that takes the row away may not come soon - the browser offline, the socket
// down. So Dismiss's hold has a timer of its own, the request deadline (`REQUEST_DEADLINE_MS`):
// Dismiss whose dismissal landed is let go then, and the row says the list is not read yet and
// why. Once the frame comes, the row goes.
test("offline, Dismiss whose dismissal landed is let go at the request deadline, and the row says why", async () => {
  const online = onlineManager.isOnline();
  const views = serveListViews();
  views.credentials.serve([expiredSecretRow()]);
  // The dismissal's answer, held until the case moves the clock, so what it sets off runs in `act`.
  const dismissal = Promise.withResolvers<void>();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockImplementation(
    () => dismissal.promise
  );
  const getPending = spyOn(api, "getCredentialPending");
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderListedSection(client);
  const name = "Dismiss expired secret request DEEL_API_KEY";
  const button = await screen.findByRole("button", { name });
  jest.useFakeTimers();
  try {
    const user = userOnFakeClock();
    onlineManager.setOnline(false);
    await user.click(button);
    await tick(0);
    expect(dismiss).toHaveBeenCalledTimes(1);
    dismissal.resolve();
    await tick(1_000);
    expect(button).toHaveAttribute("aria-disabled", "true");

    // The dismissal landed within the second before, which is when the hold's timer started.
    await tick(REQUEST_DEADLINE_MS - 2_000);
    expect(button).toHaveAttribute("aria-disabled", "true");

    await tick(2_000);
    expect(button).not.toHaveAttribute("aria-disabled");
    const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
    expect(within(row).getByText(/^Couldn't load credential requests\./).textContent).toBe(
      "Couldn't load credential requests. Dispatch could not be reached."
    );

    act(() => onlineManager.setOnline(true));
    await views.credentials.send([]);
    await tick(0);
    expect(screen.queryByRole("button", { name })).toBeNull();
    expect(getPending).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    client.clear();
    onlineManager.setOnline(online);
    realClock();
    views.restore();
    getPending.mockRestore();
    dismiss.mockRestore();
  }
});

test("renders nothing while the list loads or when it lists none, a broker-less Dispatch's answer", () => {
  for (const status of ["loading", "listed"] as const) {
    const view = renderSection({ requests: [], status });
    expect(view.container.firstChild).toBeNull();
    view.unmount();
  }
});

test("surfaces a failure to load the list instead of hiding the section", () => {
  renderSection({ requests: [], status: "failed" });
  expect(screen.getByText("Couldn't load credential requests.")).toBeDefined();
});

// INFRA-7334: a process of an older build refuses the credential requests' view, and its route
// read lands in a read that fails until the view's next frame, which the next socket's snapshot
// brings. The section draws the route's rows marked as not current (`ListNotCurrent`), never as
// current and never hidden behind a failure, and the mark goes with that snapshot. A list its
// view's frame answered draws no mark.
test("a refused view's rows are drawn marked not current until the next socket's snapshot", async () => {
  const views = serveListViews();
  views.credentials.serve([pendingSecretRow()]);
  const routed = pendingSecretRow({ identifiers: ["ROUTE_KEY"], record_id: "req-route" });
  const getPending = spyOn(api, "getCredentialPending").mockResolvedValue({ pending: [routed] });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = renderListedSection(client);
  try {
    await screen.findByText("ANTHROPIC_API_KEY");
    expect(screen.queryByText(LIST_NOT_CURRENT), "the mark on a current list").toBeNull();

    const socket = views.sockets.latest();
    await act(async () => {
      socket.receive(
        errorFrame(socket.subscribed("credential_requests").sub, "INVALID_FRAME", "unknown view")
      );
    });
    const section = await screen.findByRole("region", { name: "Credential requests" });
    await within(section).findByText("ROUTE_KEY");
    expect(within(section).getByText(LIST_NOT_CURRENT)).toHaveAttribute(
      "data-list-current",
      "false"
    );
    expect(screen.queryByText("Couldn't load credential requests.")).toBeNull();
    expect(getPending).toHaveBeenCalledTimes(1);

    socket.restart();
    await waitFor(() =>
      expect(
        screen.queryByText(LIST_NOT_CURRENT),
        "the mark after the next socket's snapshot"
      ).toBeNull()
    );
    expect(screen.getByText("ANTHROPIC_API_KEY")).toBeDefined();
    expect(screen.queryByText("ROUTE_KEY")).toBeNull();
  } finally {
    view.unmount();
    liveSocketFor(client).close();
    views.restore();
    getPending.mockRestore();
  }
});

// LEGION-587: a row whose session names a live agent links to it; one whose session names an id
// the agents list doesn't carry reads as not running, with neither mistaken for the other. Every
// line carries the full id: a request's id is an unsigned claim, and a short form is shared by
// any id with the same first eight characters.
test("a row's session reads as a running session's title, linked to its live conversation", async () => {
  const agents = answerRegistry([runningAgent()]).listAgentStates;
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: "sess-1", request: null } })],
      status: "listed",
    });
    const link = await screen.findByRole("link", { name: "Reviewing LEGION-587" });
    expect(link).toHaveAttribute("href", "/agents/sess-1/live");
    await waitFor(() =>
      expect(link.closest("[data-agent-name]")?.getAttribute("data-agent-state")).toBe("running")
    );
    expect(screen.getByRole("img", { name: "Running" })).toBeDefined();
    expect(link.closest("[data-agent-name]")?.parentElement?.textContent).toBe(
      "Reviewing LEGION-587 · sess-1 · /home/alice/legion · devbox-alice"
    );
  } finally {
    agents.mockRestore();
  }
});

// LEGION-587's review (round 3): `generatePath` does not escape its params, so a running
// session's own id - an unsigned claim nothing here can constrain the shape of - must be
// percent-encoded before it reaches the live link, or an id crafted with `/` and `..` segments
// would navigate somewhere other than `/agents/:sessionId/live`.
test("encodes a running session's id before building its live link", async () => {
  const agents = answerRegistry([runningAgent({ session_id: "../../settings" })]).listAgentStates;
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: "../../settings", request: null } })],
      status: "listed",
    });
    const link = await screen.findByRole("link", { name: "Reviewing LEGION-587" });
    expect(link).toHaveAttribute("href", "/agents/..%2F..%2Fsettings/live");
  } finally {
    agents.mockRestore();
  }
});

// An id the agents list does not carry is the agent's not-running state: its short id, marked
// not running, still linked, then its full id and "isn't running" in words, with no directory or
// machine.
test("a row's session naming an id the agents list doesn't carry reads as not running", async () => {
  const agents = answerRegistry([]).listAgentStates;
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: "sess-gone", request: null } })],
      status: "listed",
    });
    expect(await screen.findByRole("img", { name: "Not running" })).toBeDefined();
    const name = screen.getByRole("link", { name: "session:sess-gon…" });
    expect(name).toHaveAttribute("href", "/agents/sess-gone/live");
    const agent = name.closest("[data-agent-name]");
    expect(agent?.getAttribute("data-agent-state")).toBe("not-running");
    expect(agent?.parentElement?.textContent).toBe("session:sess-gon… · sess-gone isn't running.");
  } finally {
    agents.mockRestore();
  }
});

// Envoy unavailable or not configured: the agents list never answers, so an id is the agent's
// unknown state, never not running, and the line says in words, with the full id, that it
// couldn't check.
test("a row's session reads as unknown while the agents list cannot be read", async () => {
  const { listAgentStates: agents, views } = answerRegistry(new Error("envoy unavailable"));
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: "sess-gone", request: null } })],
      status: "listed",
    });
    await waitFor(() => expect(views.agents.frames()).toBeGreaterThan(0));
    expect(await screen.findByRole("img", { name: "Running state unknown" })).toBeDefined();
    expect(agents).not.toHaveBeenCalled();
    expect(
      screen.getByRole("link", { name: "session:sess-gon…" }).closest("[data-agent-name]")
        ?.parentElement?.textContent
    ).toBe("session:sess-gon… · couldn't check whether sess-gone is running.");
    expect(screen.queryByRole("img", { name: "Not running" })).not.toBeInTheDocument();
    expect(screen.queryByText(/isn't running/)).not.toBeInTheDocument();
  } finally {
    agents.mockRestore();
  }
});

// The agents list answered, but its view withheld a session (`complete` false): a row's session it
// does not carry may be the withheld one, so it reads unknown, never not running, while a session
// it carries still says where it runs.
test("a row's session an incomplete agents list doesn't carry reads as unknown, and a listed one as running", async () => {
  const { listAgentStates: agents, views } = answerRegistry([runningAgent()]);
  views.agents.complete(false);
  try {
    renderSection({
      requests: [
        pendingSecretRow({ session: { enrollment: "sess-1", request: null } }),
        pendingSecretRow({
          record_id: "req-2",
          session: { enrollment: "sess-gone", request: null },
        }),
      ],
      status: "listed",
    });
    const link = await screen.findByRole("link", { name: "Reviewing LEGION-587" });
    await waitFor(() =>
      expect(link.closest("[data-agent-name]")?.parentElement?.textContent).toBe(
        "Reviewing LEGION-587 · sess-1 · /home/alice/legion · devbox-alice"
      )
    );
    expect(
      screen.getByRole("link", { name: "session:sess-gon…" }).closest("[data-agent-name]")
        ?.parentElement?.textContent
    ).toBe("session:sess-gon… · couldn't check whether sess-gone is running.");
    expect(screen.queryByText(/isn't running/)).not.toBeInTheDocument();
    expect(agents).not.toHaveBeenCalled();
  } finally {
    agents.mockRestore();
  }
});

// A request-only session id - the common case for a host Oh My Pi session, which has no enrollment
// session_id of its own - is shown as written, with no preamble.
test("a row's request-only session id is shown with no preamble", async () => {
  const agents = answerRegistry([runningAgent()]).listAgentStates;
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: null, request: "sess-1" } })],
      status: "listed",
    });
    const link = await screen.findByRole("link", { name: "Reviewing LEGION-587" });
    expect(link).toHaveAttribute("href", "/agents/sess-1/live");
    expect(
      link
        .closest("[data-agent-name]")
        ?.parentElement?.textContent?.startsWith("Reviewing LEGION-587")
    ).toBe(true);
    expect(screen.queryByText(/says it came from/)).not.toBeInTheDocument();
  } finally {
    agents.mockRestore();
  }
});

// Repeated rows of one session share the page's scoped view, even when mounted much later.
// A new session changes that view's scope rather than fetching either roster route.
test("reads the states of its sessions once for the whole list, not once per pending row", async () => {
  const { listAgentStates, views } = answerRegistry([runningAgent()]);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (requests: CredentialPendingRow[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <AgentRegistryViews />
        <CredentialRequestsSection credentials={{ current: true, requests, status: "listed" }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  jest.useFakeTimers();
  try {
    const row1 = pendingSecretRow({ session: { enrollment: "sess-1", request: null } });
    const { rerender } = render(tree([row1]));
    await act(async () => {});
    expect(views.agents.subscribes()).toHaveLength(1);
    expect(listAgentStates).not.toHaveBeenCalled();

    // A second row of the same session mounts 11s later - past the 10s staleTime.
    await act(async () => {
      jest.advanceTimersByTime(11_000);
    });
    const row2 = pendingSecretRow({
      record_id: "req-2",
      session: { enrollment: "sess-1", request: null },
    });
    rerender(tree([row1, row2]));
    await act(async () => {});

    // A third row of it mounts another 11s later.
    await act(async () => {
      jest.advanceTimersByTime(11_000);
    });
    const row3 = pendingSecretRow({
      record_id: "req-3",
      session: { enrollment: "sess-1", request: null },
    });
    rerender(tree([row1, row2, row3]));
    await act(async () => {});

    expect(views.agents.subscribes()).toHaveLength(1);
    expect(listAgentStates).not.toHaveBeenCalled();

    // A row naming another session replaces the scoped subscription with one naming both.
    const row4 = pendingSecretRow({
      record_id: "req-4",
      session: { enrollment: "sess-4", request: null },
    });
    rerender(tree([row1, row2, row3, row4]));
    await act(async () => {});
    expect(views.agents.subscribes()).toHaveLength(2);
    const view = views.agents.subscribes()[1].view;
    expect(
      view.kind === "agents" && "query" in view ? new URLSearchParams(view.query).getAll("id") : []
    ).toEqual(["sess-1", "sess-4"]);
    expect(listAgentStates).not.toHaveBeenCalled();
  } finally {
    cleanup();
    liveSocketFor(client).close();
    client.clear();
    realClock();
    listAgentStates.mockRestore();
  }
});
