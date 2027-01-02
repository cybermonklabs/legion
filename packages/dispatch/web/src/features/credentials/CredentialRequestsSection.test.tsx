import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import type {
  CredentialPendingRow,
  CredentialRequestsPageV2,
} from "@legion/contracts/dispatch-api-v2";
import { onlineManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { realClock, tick } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { pressHeld } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { statesOf } from "../../__tests__/registry-states";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError, REQUEST_DEADLINE_MS } from "../../api/client";
import {
  type CredentialRequests,
  credentialPendingQuery,
  credentialWaitingCountQuery,
  useCredentialRequests,
} from "../../api/credential-pending";
import { DispatchQueryClient } from "../../api/query-client";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { runningAgent } from "./agent-fixture";
import { CredentialRequestsSection } from "./CredentialRequestsSection";
import { credentialPage } from "./pending-fixture";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

afterEach(cleanup);

let capabilities: Mock<typeof api.getCredentialCapabilities>;

beforeEach(() => {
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

function renderSection(
  credentials: CredentialRequests,
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) {
  return render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <CredentialRequestsSection credentials={credentials} />
      </QueryClientProvider>
    </MemoryRouter>
  );
}

test("renders every pending credential request, linking a secret row to its broker page in a new tab and a machine row to /credentials/machine", async () => {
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
  const secret = screen.getByRole("link", {
    name: /Secret request.*ANTHROPIC_API_KEY.*\(opens in a new tab\)$/s,
  });
  expect(secret).toHaveAttribute("href", "https://secrets.example.com/approve/req-1");
  expect(secret).toHaveAttribute("target", "_blank");
  expect(secret).toHaveAttribute("rel", "noopener noreferrer");
  const machine = await screen.findByRole("link", {
    name: /Machine login.*worker-7\.example\.com/s,
  });
  expect(machine).toHaveAttribute("href", "/credentials/machine");
  expect(machine.getAttribute("target")).toBeNull();
  expect(screen.getAllByText("No session named.")).toHaveLength(2);
});

test("shows a separate reason beside each secret request for the same name", async () => {
  await act(async () => {
    renderSection({
      requests: [
        pendingSecretRow({
          reason: "read the invoice",
          session: { enrollment: null, request: "session-a" },
        }),
        pendingSecretRow({
          record_id: "req-2",
          reason: "review the invoice",
          session: { enrollment: null, request: "session-b" },
        }),
      ],
      status: "listed",
    });
  });
  const [first, second] = screen.getAllByRole("listitem");
  if (!first || !second) throw new Error("Expected two credential requests");
  expect(within(first).getByText("read the invoice")).toBeDefined();
  expect(within(second).getByText("review the invoice")).toBeDefined();
});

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

test("an expired row with no deadline says only that its deadline passed", () => {
  renderSection({ requests: [expiredSecretRow({ expires_at: undefined })], status: "listed" });
  const line = screen.getByText(/^Its deadline passed/);
  expect(line.textContent).toBe("Its deadline passed");
  expect(line.querySelector("time")).toBeNull();
});

test("Dismiss on an expired row sends that record's dismissal and asks for the list and the count again", async () => {
  const user = userEvent.setup();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockResolvedValue(undefined);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(client, "invalidateQueries");
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    await user.click(
      screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
    );
    await waitFor(() => expect(dismiss.mock.calls).toEqual([["req-9", keyedAttempt]]));
    await waitFor(() =>
      expect(invalidate.mock.calls.map(([filters]) => filters?.queryKey)).toEqual([
        credentialWaitingCountQuery().queryKey,
        credentialPendingQuery().queryKey,
      ])
    );
  } finally {
    dismiss.mockRestore();
  }
});

test("Dismiss keeps the focus while the dismissal runs", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<void>();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockReturnValue(answer.promise);
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" });
    const name = "Dismiss expired secret request DEEL_API_KEY";
    const button = screen.getByRole("button", { name });
    await pressHeld(user, button, { name, sent: () => dismiss.mock.calls.length });
    expect(button).toHaveTextContent("Dismissing…");
    expect(button).toHaveAttribute("aria-busy", "true");
  } finally {
    await act(async () => answer.resolve());
    cleanup();
    dismiss.mockRestore();
  }
});

test("Dismiss hands the focus on once its write lands", async () => {
  const user = userEvent.setup();
  const write = Promise.withResolvers<void>();
  const read = Promise.withResolvers<CredentialRequestsPageV2>();
  const list = spyOn(api, "getCredentialPending")
    .mockResolvedValueOnce(credentialPage([expiredSecretRow()]))
    .mockReturnValue(read.promise);
  const dismiss = spyOn(api, "dismissCredentialRequest").mockReturnValue(write.promise);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const stopFixup = emulateChromiumFocusFixup();
  function Requests() {
    return <CredentialRequestsSection credentials={useCredentialRequests()} />;
  }
  try {
    render(
      <MemoryRouter>
        <QueryClientProvider client={client}>
          {}
          <main>
            <button type="button">Inbox filters</button>
            <Requests />
          </main>
        </QueryClientProvider>
      </MemoryRouter>
    );
    const pressed = await screen.findByRole("button", {
      name: "Dismiss expired secret request DEEL_API_KEY",
    });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(dismiss).toHaveBeenCalledTimes(1));
    await act(async () => write.resolve());
    await waitFor(() => expect(list).toHaveBeenCalledTimes(2));
    await afterFrameAndTasks();
    await act(async () => read.resolve(credentialPage([])));
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Inbox filters" }));
  } finally {
    cleanup();
    stopFixup();
    client.clear();
    dismiss.mockRestore();
    list.mockRestore();
  }
});

test("Dismiss stays held and keeps the focus after its dismissal lands, until the list is read again", async () => {
  const user = userEvent.setup();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockResolvedValue(undefined);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const reread = Promise.withResolvers<void>();
  const invalidate = spyOn(client, "invalidateQueries").mockReturnValue(reread.promise);
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    const button = screen.getByRole("button", {
      name: "Dismiss expired secret request DEEL_API_KEY",
    });
    await user.click(button);
    await waitFor(() =>
      expect(invalidate).toHaveBeenCalledWith({ queryKey: credentialPendingQuery().queryKey })
    );
    expect(dismiss.mock.calls).toEqual([["req-9", keyedAttempt]]);
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).not.toBeDisabled();
    expect(button).toHaveFocus();

    await act(async () => reread.resolve());
    await waitFor(() => expect(button).not.toHaveAttribute("aria-disabled"));
    expect(button).not.toHaveAttribute("aria-busy");
    expect(button).toHaveFocus();
  } finally {
    dismiss.mockRestore();
  }
});

test("a refused dismissal shows the broker's message and reads the list and the count again", async () => {
  const user = userEvent.setup();
  const refusal = "only an approver of this request may dismiss it";
  const dismiss = spyOn(api, "dismissCredentialRequest").mockRejectedValue(
    new ApiError(403, { code: "NOT_APPROVER", error: refusal })
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const invalidate = spyOn(client, "invalidateQueries");
  try {
    renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
    await user.click(
      screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
    );
    const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
    expect(await within(row).findByText(refusal)).toBeDefined();
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ["credential-pending"] });
  } finally {
    dismiss.mockRestore();
  }
});

test.each(lateEndings)(
  "a dismissal %s says it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
    const dismiss = spyOn(api, "dismissCredentialRequest").mockRejectedValue(
      new NetworkError("/api/v2/credential-requests/req-9/state", new TypeError("Failed to fetch"))
    );
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    jest.useFakeTimers();
    try {
      renderSection({ requests: [expiredSecretRow()], status: "listed" }, client);
      const user = userOnFakeClock();
      await user.click(
        screen.getByRole("button", { name: "Dismiss expired secret request DEEL_API_KEY" })
      );
      expect(writesOf(client).rows()).toMatchObject([{ keyed: true, status: "sending" }]);
      await end(client, dismiss);
      const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
      expect(
        within(row).getByText(
          stoppedWriteNote("the dismissal of this request", "made", {
            anew: "Pressing Dismiss again sends a new dismissal.",
            stopped,
          })
        )
      ).toBeDefined();
      expect(within(row).queryByText("Could not dismiss this request.")).toBeNull();
    } finally {
      realClock();
      dismiss.mockRestore();
    }
  }
);

function ListedSection(): ReactNode {
  return <CredentialRequestsSection credentials={useCredentialRequests()} />;
}

test("offline, Dismiss whose dismissal landed is let go at the request deadline, and the row says why", async () => {
  const online = onlineManager.isOnline();
  const getPending = spyOn(api, "getCredentialPending").mockResolvedValue(
    credentialPage([expiredSecretRow()])
  );
  const dismissal = Promise.withResolvers<void>();
  const dismiss = spyOn(api, "dismissCredentialRequest").mockImplementation(() => {
    getPending.mockResolvedValue(credentialPage([]));
    return dismissal.promise;
  });
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ListedSection />
      </QueryClientProvider>
    </MemoryRouter>
  );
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
    expect(client.getQueryState(credentialPendingQuery().queryKey)?.fetchStatus).toBe("paused");
    expect(button).toHaveAttribute("aria-disabled", "true");

    await tick(REQUEST_DEADLINE_MS - 2_000);
    expect(button).toHaveAttribute("aria-disabled", "true");

    await tick(2_000);
    expect(button).not.toHaveAttribute("aria-disabled");
    const row = screen.getByText("DEEL_API_KEY").closest("li") as HTMLElement;
    expect(within(row).getByText(/^Couldn't load credential requests\./).textContent).toBe(
      "Couldn't load credential requests. Dispatch could not be reached."
    );

    act(() => onlineManager.setOnline(true));
    await tick(0);
    expect(screen.queryByRole("button", { name })).toBeNull();
  } finally {
    view.unmount();
    client.clear();
    onlineManager.setOnline(online);
    realClock();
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

const MORE = "Show more credential requests";
const NEXT = "/api/v2/me/credential-requests?limit=50&page_token=1";

async function withFirstPage(
  rows: CredentialPendingRow[],
  use: (page: {
    readonly list: Mock<typeof api.getCredentialPending>;
    readonly more: HTMLElement;
    readonly client: QueryClient;
    readonly user: UserEvent;
  }) => Promise<void>
): Promise<void> {
  const user = userEvent.setup();
  const list = spyOn(api, "getCredentialPending").mockResolvedValueOnce(credentialPage(rows, NEXT));
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <main>
          <button type="button">Inbox filters</button>
          <ListedSection />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  try {
    await use({ client, list, more: await screen.findByRole("button", { name: MORE }), user });
  } finally {
    view.unmount();
    client.clear();
    list.mockRestore();
  }
}

const names = () =>
  screen.getAllByRole("listitem").map((row) => row.textContent?.match(/[A-Z_]+_KEY/)?.[0]);

test("Show more reads the page after the first, draws its rows below the first's, and hands the focus to its first row once no page is left", async () => {
  const first = pendingSecretRow({ approve_url: "https://secrets.example.com/approve/req-1" });
  const second = pendingSecretRow({
    approve_url: "https://secrets.example.com/approve/req-2",
    identifiers: ["DEMO_API_KEY"],
    record_id: "req-2",
  });
  await withFirstPage([first], async ({ list, more, user }) => {
    const next = Promise.withResolvers<CredentialRequestsPageV2>();
    list.mockReturnValue(next.promise);
    await pressHeld(user, more, { name: MORE, sent: () => list.mock.calls.length - 1 });
    expect(list.mock.calls).toEqual([[undefined], [NEXT]]);
    expect(names()).toEqual(["ANTHROPIC_API_KEY"]);

    await act(async () => next.resolve(credentialPage([second, expiredSecretRow()])));
    await waitFor(() => expect(more).not.toBeInTheDocument());
    expect(names()).toEqual(["ANTHROPIC_API_KEY", "DEMO_API_KEY", "DEEL_API_KEY"]);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("link", { name: /DEMO_API_KEY/ }));
  });
});

test("a request that awaits a decision on the next page is drawn above the expired ones of the first, and takes the focus", async () => {
  const waiting = pendingSecretRow({
    approve_url: "https://secrets.example.com/approve/req-2",
    identifiers: ["DEMO_API_KEY"],
    record_id: "req-2",
  });
  await withFirstPage([expiredSecretRow(), pendingSecretRow()], async ({ list, more, user }) => {
    expect(names()).toEqual(["ANTHROPIC_API_KEY", "DEEL_API_KEY"]);
    list.mockResolvedValueOnce(credentialPage([waiting]));
    act(() => more.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(more).not.toBeInTheDocument());
    expect(names()).toEqual(["ANTHROPIC_API_KEY", "DEMO_API_KEY", "DEEL_API_KEY"]);
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("link", { name: /DEMO_API_KEY/ }));
  });
});

test("a next page that is refused says so and keeps the rows, and Retry asks for that page again", async () => {
  await withFirstPage([pendingSecretRow()], async ({ list, more, user }) => {
    list.mockRejectedValueOnce(new ApiError(400, { code: "PAGE_TOKEN_INVALID" }));
    act(() => more.focus());
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Couldn't load more credential requests."
    );
    expect(names()).toEqual(["ANTHROPIC_API_KEY"]);
    const retry = screen.getByRole("button", { name: "Retry" });
    expect(retry).toHaveFocus();

    list.mockResolvedValueOnce(credentialPage([expiredSecretRow()]));
    await user.keyboard("{Enter}");
    await waitFor(() => expect(names()).toEqual(["ANTHROPIC_API_KEY", "DEEL_API_KEY"]));
    expect(list.mock.calls).toEqual([[undefined], [NEXT], [NEXT]]);
    expect(screen.queryByRole("alert")).toBeNull();
  });
});

test("a poll that leaves no next page hands the focus from Show more to the row above it", async () => {
  const row = pendingSecretRow({ approve_url: "https://secrets.example.com/approve/req-1" });
  await withFirstPage([row], async ({ client, list, more }) => {
    act(() => more.focus());
    list.mockResolvedValueOnce(credentialPage([row]));
    await act(() => client.refetchQueries({ queryKey: credentialPendingQuery().queryKey }));
    await waitFor(() => expect(more).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(document.activeElement).toBe(screen.getByRole("link", { name: /ANTHROPIC_API_KEY/ }));
  });
});

test("a row's session reads as a running session's title, linked to its live conversation", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([runningAgent()]));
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

test("encodes a running session's id before building its live link", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent({ session_id: "../../settings" })])
  );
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

test("a row's session naming an id the agents list doesn't carry reads as not running", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([]));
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

test("a row's session reads as unknown while the agents list cannot be read", async () => {
  const agents = spyOn(api, "listAgentStates").mockRejectedValue(new Error("envoy unavailable"));
  try {
    renderSection({
      requests: [pendingSecretRow({ session: { enrollment: "sess-gone", request: null } })],
      status: "listed",
    });
    await waitFor(() => expect(agents).toHaveBeenCalled());
    expect(await screen.findByRole("img", { name: "Running state unknown" })).toBeDefined();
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

test("a row's request-only session id is shown with no preamble", async () => {
  const agents = spyOn(api, "listAgentStates").mockImplementation(statesOf([runningAgent()]));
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

test("reads the states of its sessions once for the whole list, not once per pending row", async () => {
  const listAgentStates = spyOn(api, "listAgentStates").mockImplementation(
    statesOf([runningAgent()])
  );
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = (requests: CredentialPendingRow[]) => (
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <CredentialRequestsSection credentials={{ requests, status: "listed" }} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  jest.useFakeTimers();
  try {
    const row1 = pendingSecretRow({ session: { enrollment: "sess-1", request: null } });
    const { rerender } = render(tree([row1]));
    await act(async () => {});
    expect(listAgentStates).toHaveBeenCalledTimes(1);

    await act(async () => {
      jest.advanceTimersByTime(11_000);
    });
    const row2 = pendingSecretRow({
      record_id: "req-2",
      session: { enrollment: "sess-1", request: null },
    });
    rerender(tree([row1, row2]));
    await act(async () => {});

    await act(async () => {
      jest.advanceTimersByTime(11_000);
    });
    const row3 = pendingSecretRow({
      record_id: "req-3",
      session: { enrollment: "sess-1", request: null },
    });
    rerender(tree([row1, row2, row3]));
    await act(async () => {});

    expect(listAgentStates).toHaveBeenCalledTimes(1);

    const row4 = pendingSecretRow({
      record_id: "req-4",
      session: { enrollment: "sess-4", request: null },
    });
    rerender(tree([row1, row2, row3, row4]));
    await act(async () => {});
    expect(listAgentStates).toHaveBeenCalledTimes(2);
    expect(listAgentStates.mock.calls[1]?.[0]).toEqual(["sess-1", "sess-4"]);
  } finally {
    jest.useRealTimers();
    listAgentStates.mockRestore();
  }
});
