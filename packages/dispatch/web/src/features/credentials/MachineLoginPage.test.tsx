import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import type { DecisionResponse, RecordResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { disarm } from "../../__tests__/armed-press";
import { realClock } from "../../__tests__/fake-clock";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { focusedName, pressHeld, tabComesBackTo } from "../../__tests__/held-press";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { lateEndings } from "../../__tests__/late-endings";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api, NetworkError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import { pressIsArmedOwn } from "../../components/focus-place";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stoppedWriteNote } from "../writes/keyed-write";
import { writesOf } from "../writes/useWrites";
import { MachineLoginPage } from "./MachineLoginPage";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function machineRecord(overrides: Partial<RecordResponse> = {}): RecordResponse {
  const { dispatch_scopes = null, ...rest } = overrides;
  return {
    approver: "sami",
    decided: null,
    dispatch_scopes,
    enrollment: null,
    expires_at: "2026-09-27T01:00:00Z",
    identifiers: ["worker-7.example.com"],
    kind: "launcher_credential",
    lifetime_seconds: 900,
    machine_account: null,
    reason: "",
    record_id: "req-2",
    requested_at: "2026-09-27T00:00:00Z",
    rules_version: "v3",
    service: null,
    session: { enrollment: null, request: null },
    state: "pending",
    thumbprint: null,
    ...rest,
  };
}

function renderPage() {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter initialEntries={["/credentials/machine"]}>
      <QueryClientProvider client={queryClient}>
        <main>
          <MachineLoginPage />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  return queryClient;
}

const boxAccount = "workstations@example-project.iam.gserviceaccount.com";
const boxThumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs";

async function lookUpBoxApprove(check: (user: UserEvent, client: QueryClient) => Promise<void>) {
  const user = userEvent.setup();
  const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue(
    machineRecord({
      identifiers: [],
      kind: "person_signin_approve",
      lifetime_seconds: null,
      machine_account: boxAccount,
      rules_version: "",
      thumbprint: boxThumbprint,
    })
  );
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  try {
    const queryClient = renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    await screen.findByRole("button", { name: "Approve" });
    await check(user, queryClient);
  } finally {
    cleanup();
    lookup.mockRestore();
    getMachineLogins.mockRestore();
  }
}

test("a box-approve request shows its machine, its key and an unticked approve choice", async () => {
  await lookUpBoxApprove(async () => {
    expect(screen.getByText(boxAccount)).toBeInTheDocument();
    expect(screen.getByText("key NzbLsXh8uDCc…")).toHaveAttribute("title", boxThumbprint);
    expect(screen.getAllByRole("checkbox")).toHaveLength(1);
    expect(screen.getByRole("checkbox", { name: "Approve as you" })).not.toBeChecked();
    expect(screen.getByText(/Creates and approves no credential/)).toBeInTheDocument();
  });
});

test("the approve choice ticks on its words and on Space, and not on Enter", async () => {
  await lookUpBoxApprove(async (user) => {
    const choice = screen.getByRole("checkbox", { name: "Approve as you" });
    await user.click(screen.getByText("Approve as you"));
    expect(choice).toBeChecked();
    act(() => choice.focus());
    await user.keyboard(" ");
    expect(choice).not.toBeChecked();
    await user.keyboard("{Enter}");
    expect(choice).not.toBeChecked();
    expect(choice).toHaveFocus();
  });
});

test("ticking approve and pressing Approve sends scopes [approve] through the v1 approve route", async () => {
  const approve = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: null,
    state: "approved",
  });
  try {
    await lookUpBoxApprove(async (user) => {
      await user.click(screen.getByRole("checkbox", { name: "Approve as you" }));
      await user.click(screen.getByRole("button", { name: "Approve" }));
      await waitFor(() =>
        expect(approve).toHaveBeenCalledWith(
          "req-2",
          { code: "ABCD-1234", scopes: ["approve"] },
          keyedAttempt
        )
      );
      await screen.findByText(/^Approved\./);
    });
  } finally {
    approve.mockRestore();
  }
});

test("pressing Approve with approve unticked sends no scope and shows the broker's SCOPES_REQUIRED", async () => {
  const refusal = 'a box-approve approval requires scopes: ["approve"]';
  const approve = spyOn(api, "approveCredentialRecord").mockRejectedValue(
    new ApiError(400, { code: "SCOPES_REQUIRED", error: refusal })
  );
  try {
    await lookUpBoxApprove(async (user) => {
      await user.click(screen.getByRole("button", { name: "Approve" }));
      expect(await screen.findByText(refusal)).toBeInTheDocument();
      expect(approve).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: [] },
        keyedAttempt
      );
      expect(screen.getByRole("checkbox", { name: "Approve as you" })).not.toBeChecked();
    });
  } finally {
    approve.mockRestore();
  }
});

test("Deny on a box-approve request sends the code", async () => {
  const deny = spyOn(api, "denyCredentialRecord").mockResolvedValue(
    machineRecord({ state: "denied" })
  );
  try {
    await lookUpBoxApprove(async (user, queryClient) => {
      const invalidate = spyOn(queryClient, "invalidateQueries");
      await user.click(screen.getByRole("button", { name: "Deny" }));
      await waitFor(() =>
        expect(deny).toHaveBeenCalledWith("req-2", { code: "ABCD-1234" }, keyedAttempt)
      );
      await screen.findByText(/^denied/i);
      expect(invalidate).not.toHaveBeenCalled();
    });
  } finally {
    deny.mockRestore();
  }
});

test("pressing Approve on a box-approve request shows it approved, with no credential line", async () => {
  const approve = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: null,
    state: "approved",
  });
  try {
    await lookUpBoxApprove(async (user, queryClient) => {
      const invalidate = spyOn(queryClient, "invalidateQueries");
      await user.click(screen.getByRole("checkbox", { name: "Approve as you" }));
      await user.click(screen.getByRole("button", { name: "Approve" }));
      expect(
        await screen.findByText(
          "Approved. This box sign-in was given approve, which it keeps until the sign-in is revoked in Settings."
        )
      ).toBeInTheDocument();
      expect(screen.queryByText(/^Credential /)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Deny" })).not.toBeInTheDocument();
      expect(invalidate.mock.calls).toEqual([[{ queryKey: ["signins"] }]]);
    });
  } finally {
    approve.mockRestore();
  }
});

test("Look up keeps the focus while the lookup runs", async () => {
  const user = userEvent.setup();
  const answer = Promise.withResolvers<RecordResponse>();
  const lookup = spyOn(api, "lookupMachineCredential").mockReturnValue(answer.promise);
  const logins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  try {
    renderPage();
    const code = screen.getByLabelText("Code shown on the machine");
    const button = screen.getByRole("button", { name: "Look up" });
    const reason = "Enter the code shown on the machine.";
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(button).toHaveAttribute("title", reason);
    expect(button).toHaveAccessibleDescription(reason);
    expect(await tabComesBackTo(user, button)).toBe(false);
    await user.click(code);
    await user.keyboard("{Enter}");
    expect(lookup).not.toHaveBeenCalled();
    await user.paste("abcd1234");
    expect(button).not.toHaveAttribute("aria-disabled");
    disarm();
    expect(pressIsArmedOwn(button)).toBe(false);
    await pressHeld(user, button, { name: "Look up", sent: () => lookup.mock.calls.length });
    expect(pressIsArmedOwn(button)).toBe(true);
    expect(button).toHaveTextContent("Looking up…");
    expect(button).toHaveAttribute("aria-busy", "true");
    await user.clear(code);
    expect(button).toHaveAttribute("aria-disabled", "true");
    await user.keyboard("{Enter}");
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(await tabComesBackTo(user, button)).toBe(true);
    expect(button).not.toHaveAttribute("disabled");
  } finally {
    await act(async () => answer.resolve(machineRecord()));
    cleanup();
    lookup.mockRestore();
    logins.mockRestore();
  }
});

test.each([
  {
    busy: "Approving…",
    name: "Approve",
    title: "Approve keeps the focus while the approval runs",
  },
  { busy: "Denying…", name: "Deny", title: "Deny keeps the focus while the denial runs" },
])("$title", async ({ busy, name }) => {
  const user = userEvent.setup();
  const approval = Promise.withResolvers<DecisionResponse>();
  const denial = Promise.withResolvers<RecordResponse>();
  const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue(machineRecord());
  const logins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approve = spyOn(api, "approveCredentialRecord").mockReturnValue(approval.promise);
  const deny = spyOn(api, "denyCredentialRecord").mockReturnValue(denial.promise);
  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    const button = await screen.findByRole("button", { name });
    const other = screen.getByRole("button", { name: name === "Approve" ? "Deny" : "Approve" });
    const sent = () => approve.mock.calls.length + deny.mock.calls.length;
    await pressHeld(user, button, { name, sent });
    expect(button).toHaveTextContent(busy);
    expect(button).toHaveAttribute("aria-busy", "true");
    expect(other).toHaveAttribute("aria-disabled", "true");
    expect(other).toHaveAttribute("aria-busy", "true");
    await user.click(other);
    expect(sent()).toBe(1);
  } finally {
    await act(async () => {
      approval.resolve({ credential_id: "cred-9", state: "approved" });
      denial.resolve(machineRecord({ state: "denied" }));
    });
    cleanup();
    lookup.mockRestore();
    logins.mockRestore();
    approve.mockRestore();
    deny.mockRestore();
  }
});

test.each([
  ["Approve", "answered", 403],
  ["Approve", "saved before", 404],
  ["Deny", "saved before", 403],
] as const)(
  "%s, %s, leaves the focus on Look up when Dispatch answers the reads after it with %i",
  async (name, end, status) => {
    const user = userEvent.setup();
    const refused = new ApiError(status, { error: "not yours" });
    const read = Promise.withResolvers<never>();
    const savedBefore = new ApiError(409, { code: "KEY_COMMITTED", error: "already made" });
    const decision = Promise.withResolvers<DecisionResponse>();
    const lookup = spyOn(api, "lookupMachineCredential")
      .mockResolvedValueOnce(machineRecord())
      .mockReturnValue(read.promise);
    const logins = spyOn(api, "getMachineLogins").mockResolvedValueOnce([
      {
        approved_by: "ada@example.com",
        credential_id: "cred-devbox",
        dispatch_scopes: null,
        expired: false,
        expires_at: "2026-10-10T12:00:00Z",
        host: "devbox.example.com",
        issued_at: "2026-10-03T12:00:00Z",
        person: null,
        reason: "",
        service: null,
        subject: null,
      },
    ]);
    const approve = spyOn(api, "approveCredentialRecord").mockReturnValue(decision.promise);
    const denial = Promise.withResolvers<never>();
    const deny = spyOn(api, "denyCredentialRecord").mockReturnValue(denial.promise);
    const stopFixup = emulateChromiumFocusFixup();
    const queryClient = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      render(
        <MemoryRouter initialEntries={["/credentials/machine"]}>
          <QueryClientProvider client={queryClient}>
            <main>
              <MachineLoginPage />
            </main>
          </QueryClientProvider>
        </MemoryRouter>
      );
      await screen.findByRole("button", { name: "Revoke" });
      logins.mockReturnValue(read.promise);
      await user.click(screen.getByLabelText("Code shown on the machine"));
      await user.paste("abcd1234");
      await user.click(screen.getByRole("button", { name: "Look up" }));
      const pressed = await screen.findByRole("button", { name });
      await afterFrameAndTasks();
      act(() => pressed.focus());
      await user.keyboard("{Enter}");
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => {
        if (name === "Deny") denial.reject(savedBefore);
        else if (end === "saved before") decision.reject(savedBefore);
        else decision.resolve({ credential_id: "cred-9", state: "approved" });
      });
      await waitFor(() => expect(pressed).not.toBeInTheDocument());
      await afterFrameAndTasks();
      await afterFrameAndTasks();
      await act(async () => read.reject(refused));
      await screen.findByText("Couldn't load machine logins.");
      if (end === "saved before") await screen.findByText("not yours");
      await afterFrameAndTasks();
      const landing = screen.getByRole("button", { name: "Look up" });
      expect(focusedName(landing, "Look up")).toBe("Look up");
    } finally {
      cleanup();
      queryClient.clear();
      stopFixup();
      for (const stub of [lookup, logins, approve, deny]) stub.mockRestore();
    }
  }
);

test.each(["Approve", "Deny"])("%s hands the focus on once its decision lands", async (name) => {
  const user = userEvent.setup();
  const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue(machineRecord());
  const logins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approve = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });
  const deny = spyOn(api, "denyCredentialRecord").mockResolvedValue(
    machineRecord({ state: "denied" })
  );
  const stopFixup = emulateChromiumFocusFixup();
  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    const pressed = await screen.findByRole("button", { name });
    act(() => pressed.focus());
    await user.keyboard("{Enter}");
    await waitFor(() => expect(pressed).not.toBeInTheDocument());
    await afterFrameAndTasks();
    expect(screen.getByRole("button", { name: "Look up" })).toHaveFocus();
  } finally {
    cleanup();
    stopFixup();
    lookup.mockRestore();
    logins.mockRestore();
    approve.mockRestore();
    deny.mockRestore();
  }
});

test("code -> lookup -> Approve posts the looked-up code", async () => {
  const user = userEvent.setup();
  const record = machineRecord();
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();

    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    await waitFor(() =>
      expect(lookupMachineCredential).toHaveBeenCalledWith("ABCD-1234", keyedAttempt)
    );
    expect(await screen.findByText("worker-7.example.com")).toBeDefined();

    await user.click(screen.getByRole("button", { name: "Approve" }));

    await waitFor(() => expect(approveCredentialRecord).toHaveBeenCalledTimes(1));
    expect(approveCredentialRecord).toHaveBeenCalledWith(
      "req-2",
      { code: "ABCD-1234" },
      keyedAttempt
    );
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

function storedWrites(): { readonly name: string; readonly code: boolean }[] {
  const stored: { name: string; code: boolean }[] = [];
  for (let at = 0; at < window.sessionStorage.length; at += 1) {
    const name = window.sessionStorage.key(at);
    if (name === null || !name.startsWith("dispatch.write:")) continue;
    const code = /abcd-?1234/i.test(window.sessionStorage.getItem(name) ?? "");
    stored.push({ code, name });
  }
  return stored;
}

test.each([
  ["a lookup", undefined],
  ["an approval", "Approve"],
  ["a denial", "Deny"],
] as const)(
  "the code of %s still out is in no storage of the tab, and leaving still asks first",
  async (_write, press) => {
    const user = userEvent.setup();
    const out = Promise.withResolvers<Response>();
    const fetched = spyOn(globalThis, "fetch").mockImplementation(((input: RequestInfo | URL) =>
      press !== undefined && String(input).endsWith("/machine-login-lookups")
        ? Promise.resolve(Response.json(machineRecord()))
        : out.promise) as typeof fetch);
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    let queryClient: QueryClient | undefined;
    try {
      queryClient = renderPage();
      queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
      await user.click(screen.getByLabelText("Code shown on the machine"));
      await user.paste("abcd1234");
      await user.click(screen.getByRole("button", { name: "Look up" }));
      if (press !== undefined) {
        await screen.findByText("worker-7.example.com");
        await user.click(screen.getByRole("button", { name: press }));
      }
      await waitFor(() => expect(fetched).toHaveBeenCalledTimes(press === undefined ? 1 : 2));
      expect(JSON.stringify(fetched.mock.calls.at(-1)?.[1]?.body)).toContain("ABCD-1234");
      expect(storedWrites()).toEqual([]);
      const leaving = new Event("beforeunload", { cancelable: true });
      window.dispatchEvent(leaving);
      expect(leaving.defaultPrevented).toBe(true);
    } finally {
      cleanup();
      if (queryClient !== undefined) writesOf(queryClient).clear();
      fetched.mockRestore();
      getMachineLogins.mockRestore();
      window.sessionStorage.clear();
    }
  }
);

test("a Dispatch sign-in shows its asked scopes and sends the ticked subset", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["person"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    const person = await screen.findByRole("checkbox", { name: "Act as you" });
    expect(person).toBeChecked();
    expect(
      screen.getByText(
        "Whatever is ticked, approving lets this session or tool write in Dispatch and work on Envoy as its own session within your projects, and it reads no secret; Act as you adds acting as you."
      )
    ).toBeDefined();

    await user.click(person);
    expect(person).not.toBeChecked();
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: [] },
        keyedAttempt
      )
    );
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("a Dispatch sign-in requesting only issue-create offers and approves only Create issues", async () => {
  const user = userEvent.setup();
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(
    machineRecord({ dispatch_scopes: ["issue-create"] })
  );
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    expect(await screen.findByRole("checkbox", { name: "Create issues" })).toBeChecked();
    expect(screen.queryByRole("checkbox", { name: "Act as you" })).toBeNull();
    expect(screen.queryByRole("checkbox", { name: "Set P0" })).toBeNull();

    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: ["issue-create"] },
        keyedAttempt
      )
    );
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("an approved Dispatch sign-in names the scopes Approve sent, not the ones it asked", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["person"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    await user.click(await screen.findByRole("checkbox", { name: "Act as you" }));
    await user.click(screen.getByRole("button", { name: "Approve" }));

    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch with no scope."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("an approved Dispatch sign-in with a reason names it beside its host", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["person"], reason: "the release tool" });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    await user.click(await screen.findByRole("button", { name: "Approve" }));

    expect(
      await screen.findByText(
        "Approved. worker-7.example.com (the release tool) is signed in to Dispatch with Act as you."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("an approval still out keeps the scopes its press sent, whatever the boxes hold after", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["person"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const decided = Promise.withResolvers<DecisionResponse>();
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockReturnValue(
    decided.promise
  );

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));
    const person = await screen.findByRole("checkbox", { name: "Act as you" });
    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: ["person"] },
        keyedAttempt
      )
    );

    await user.click(person);
    await act(async () => {
      decided.resolve({ credential_id: "cred-9", state: "approved" });
    });

    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch with Act as you."
      )
    ).toBeDefined();
    expect(approveCredentialRecord).toHaveBeenCalledTimes(1);
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("a Dispatch sign-in's unknown scope shows as its word, unticked, and is sent only once ticked", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["person", "triage"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    const person = await screen.findByRole("checkbox", { name: "Act as you" });
    const triage = screen.getByRole("checkbox", { name: "triage" });
    expect(person).toBeChecked();
    expect(triage).not.toBeChecked();
    expect(
      screen.getByText("This page does not know what this scope allows: tick it only if you do.")
    ).toBeDefined();

    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: ["person"] },
        keyedAttempt
      )
    );
    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch with Act as you."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("a Dispatch sign-in asking for p0 draws it unticked, and Approve without ticking it sends no p0", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["p0", "person"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    const p0 = await screen.findByRole("checkbox", { name: "Set P0" });
    const person = screen.getByRole("checkbox", { name: "Act as you" });
    expect(p0).not.toBeChecked();
    expect(person).toBeChecked();
    expect(
      screen.getByText("Makes work P0: sets P0, or moves, clears or files work under a P0 issue.")
    ).toBeDefined();

    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: ["person"] },
        keyedAttempt
      )
    );
    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch with Act as you."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("a Dispatch sign-in's p0, once its person ticks it, is sent with the approval", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: ["p0", "person"] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
  const approveCredentialRecord = spyOn(api, "approveCredentialRecord").mockResolvedValue({
    credential_id: "cred-9",
    state: "approved",
  });

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    const p0 = await screen.findByRole("checkbox", { name: "Set P0" });
    await user.click(p0);
    expect(p0).toBeChecked();

    await user.click(screen.getByRole("button", { name: "Approve" }));
    await waitFor(() =>
      expect(approveCredentialRecord).toHaveBeenCalledWith(
        "req-2",
        { code: "ABCD-1234", scopes: ["person", "p0"] },
        keyedAttempt
      )
    );
    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch with Act as you, Set P0."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
    approveCredentialRecord.mockRestore();
  }
});

test("a Dispatch sign-in that asks for no scope says so, and only what approving it allows", async () => {
  const user = userEvent.setup();
  const record = machineRecord({ dispatch_scopes: [] });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    expect(await screen.findByText("It asks for no scope.")).toBeDefined();
    expect(screen.queryByRole("checkbox")).toBeNull();
    expect(
      screen.getByText(
        "Approving lets this session or tool write in Dispatch and work on Envoy as its own session within your projects, and it reads no secret."
      )
    ).toBeDefined();
    expect(screen.queryByText(/Whatever is ticked/)).toBeNull();
    expect(screen.queryByText(/Act as you/)).toBeNull();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
  }
});

test("a Dispatch sign-in looked up once approved names what it asked for, not what was approved", async () => {
  const user = userEvent.setup();
  const record = machineRecord({
    decided: { at: "2026-09-27T00:05:00Z", credential_id: "cred-9", event: "approved" },
    dispatch_scopes: ["person"],
    state: "approved",
  });
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockResolvedValue(record);
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);

  try {
    renderPage();
    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("abcd1234");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    expect(
      await screen.findByText(
        "Approved. worker-7.example.com is signed in to Dispatch. It asked for Act as you; Machine logins below names the scopes approved."
      )
    ).toBeDefined();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
  }
});

test("a NO_SUCH_CODE lookup failure renders inline under the input and describes it", async () => {
  const user = userEvent.setup();
  const lookupMachineCredential = spyOn(api, "lookupMachineCredential").mockRejectedValue(
    new ApiError(404, { code: "NO_SUCH_CODE", error: "No pending request matches that code." })
  );
  const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);

  try {
    renderPage();

    await user.click(screen.getByLabelText("Code shown on the machine"));
    await user.paste("zzzz9999");
    await user.click(screen.getByRole("button", { name: "Look up" }));

    expect(await screen.findByText("No pending request matches that code.")).toBeDefined();
    expect(screen.getByLabelText("Code shown on the machine")).toHaveAccessibleDescription(
      "No pending request matches that code."
    );
    expect(screen.queryByText("worker-7.example.com")).not.toBeInTheDocument();
  } finally {
    cleanup();
    lookupMachineCredential.mockRestore();
    getMachineLogins.mockRestore();
  }
});

const dropped = () => new NetworkError("/api/v1/credential-requests", new TypeError("Failed"));

async function stoppedPage(
  queryClient: QueryClient,
  answerLookup?: (record: RecordResponse) => void
) {
  const user = userOnFakeClock();
  render(
    <MemoryRouter initialEntries={["/credentials/machine"]}>
      <QueryClientProvider client={queryClient}>
        <main>
          <MachineLoginPage />
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
  await user.click(screen.getByLabelText("Code shown on the machine"));
  await user.paste("abcd1234");
  await user.click(screen.getByRole("button", { name: "Look up" }));
  if (answerLookup !== undefined) {
    await act(async () => {
      answerLookup(machineRecord());
    });
    await screen.findByText("worker-7.example.com");
  }
  return user;
}

test.each(lateEndings)(
  "a lookup %s says it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const lookup = spyOn(api, "lookupMachineCredential").mockRejectedValue(dropped());
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      await stoppedPage(queryClient);
      await end(queryClient, lookup);
      expect(
        screen.getByText(
          stoppedWriteNote("the lookup of that code", "made", {
            anew: "Look up sends the code in the field as a new lookup.",
            stopped,
          })
        )
      ).toBeDefined();
    } finally {
      realClock();
      cleanup();
      queryClient.clear();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
    }
  }
);

test.each(lateEndings)(
  "an approval %s says it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const lookedUp = Promise.withResolvers<RecordResponse>();
    const lookup = spyOn(api, "lookupMachineCredential").mockReturnValue(lookedUp.promise);
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    const approve = spyOn(api, "approveCredentialRecord").mockRejectedValue(dropped());
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const user = await stoppedPage(queryClient, lookedUp.resolve);
      await user.click(screen.getByRole("button", { name: "Approve" }));
      await end(queryClient, approve);
      expect(
        screen.getByText(
          stoppedWriteNote("the approval", "made", {
            anew: "Pressing Approve again sends a new approval.",
            stopped,
          })
        )
      ).toBeDefined();
    } finally {
      realClock();
      cleanup();
      queryClient.clear();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
      approve.mockRestore();
    }
  }
);

test.each(lateEndings)(
  "a denial %s says it may have been made, not that it failed",
  async (_ending, { end, stopped }) => {
    jest.useFakeTimers();
    const lookedUp = Promise.withResolvers<RecordResponse>();
    const lookup = spyOn(api, "lookupMachineCredential").mockReturnValue(lookedUp.promise);
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    const deny = spyOn(api, "denyCredentialRecord").mockRejectedValue(dropped());
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    try {
      const user = await stoppedPage(queryClient, lookedUp.resolve);
      await user.click(screen.getByRole("button", { name: "Deny" }));
      expect(writesOf(queryClient).rows()).toMatchObject([{ keyed: true, status: "sending" }]);
      await end(queryClient, deny);
      expect(
        screen.getByText(
          stoppedWriteNote("the denial", "made", {
            anew: "Pressing Deny again sends a new denial.",
            stopped,
          })
        )
      ).toBeDefined();
    } finally {
      realClock();
      cleanup();
      queryClient.clear();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
      deny.mockRestore();
    }
  }
);
