import { expect, spyOn, test } from "bun:test";
import type { RecordResponse } from "@legion/contracts";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { cleanup, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";
import { api } from "../../api/client";
import { credentialWaitingCountQuery } from "../../api/credential-pending";
import { MachineLoginPage } from "./MachineLoginPage";

function machineRecord(decided: RecordResponse["decided"] = null): RecordResponse {
  return {
    approver: "sami",
    decided,
    dispatch_scopes: null,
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
    state: decided === null ? "pending" : decided.event,
    thumbprint: null,
  };
}

function WaitingCount(): null {
  useQuery(credentialWaitingCountQuery());
  return null;
}

async function lookUp(recordFact = "worker-7.example.com") {
  const user = userEvent.setup();
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter initialEntries={["/credentials/machine"]}>
      <QueryClientProvider client={queryClient}>
        <WaitingCount />
        <MachineLoginPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  await user.click(screen.getByLabelText("Code shown on the machine"));
  await user.paste("abcd1234");
  await user.click(screen.getByRole("button", { name: "Look up" }));
  expect(await screen.findByText(recordFact)).toBeDefined();
}

for (const [button, word] of [
  ["Approve", /^Approved\./],
  ["Deny", /^denied/i],
] as const) {
  test(`after ${button} succeeds the machine-login page shows the decision and no decision buttons, and the count of waiting requests is asked for again`, async () => {
    const user = userEvent.setup();
    const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue(machineRecord());
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    const approve = spyOn(api, "approveCredentialRecord").mockResolvedValue({
      credential_id: "cred-9",
      state: "approved",
    });
    const deny = spyOn(api, "denyCredentialRecord").mockResolvedValue({
      ...machineRecord(),
      state: "denied",
    });
    const waitingCount = spyOn(api, "getCredentialWaitingCount").mockResolvedValue(1);
    try {
      await lookUp();
      expect(waitingCount).toHaveBeenCalledTimes(1);
      await user.click(screen.getByRole("button", { name: button }));
      await waitFor(() =>
        expect((button === "Approve" ? approve : deny).mock.calls.length).toBe(1)
      );
      await waitFor(() =>
        expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument()
      );
      expect(screen.queryByRole("button", { name: "Deny" })).not.toBeInTheDocument();
      expect(screen.getByText(word)).toBeDefined();
      expect(screen.queryByText(/^Approving lets/)).not.toBeInTheDocument();
      await waitFor(() => expect(waitingCount).toHaveBeenCalledTimes(2));
    } finally {
      cleanup();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
      approve.mockRestore();
      deny.mockRestore();
      waitingCount.mockRestore();
    }
  });
}

for (const [decided, word] of [
  [{ at: "2026-09-27T00:05:00Z", credential_id: "cred-9", event: "approved" }, /^Approved\./],
  [{ at: "2026-09-27T00:05:00Z", credential_id: null, event: "denied" }, /^denied/i],
] as const) {
  test(`a looked-up login already ${decided.event} shows its decision and no decision buttons`, async () => {
    const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue(
      machineRecord({ ...decided })
    );
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    try {
      await lookUp();
      expect(screen.getByText(word)).toBeDefined();
      expect(screen.queryByText(/^Approving lets/)).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Deny" })).not.toBeInTheDocument();
      if (decided.credential_id === null) {
        expect(screen.queryByText(/^Credential /)).not.toBeInTheDocument();
      } else {
        expect(screen.getByText(`Credential ${decided.credential_id}`)).toBeDefined();
      }
    } finally {
      cleanup();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
    }
  });
}

for (const [when, decided] of [
  ["before the sweep", null],
  ["after the sweep", { at: "2026-09-27T01:00:00Z", credential_id: null, event: "expired" }],
] as const) {
  test(`a looked-up login that expired before anyone decided it offers no decision (${when})`, async () => {
    const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue({
      ...machineRecord(decided === null ? null : { ...decided }),
      state: "expired",
    });
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    try {
      await lookUp();
      expect(screen.getByText("This login expired before anyone decided it.")).toBeDefined();
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Deny" })).not.toBeInTheDocument();
      expect(screen.queryByText(/^Approving lets/)).not.toBeInTheDocument();
    } finally {
      cleanup();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
    }
  });
}

for (const [state, message] of [
  [
    "approved",
    "Approved. This box sign-in was given approve, which it keeps until the sign-in is revoked in Settings.",
  ],
  ["denied", "Denied. This request granted no approve scope."],
  ["expired", "This request expired before anyone decided it."],
  ["revoked", "This box sign-in was revoked."],
] as const) {
  test(`a box-approve request decided ${state} shows that and no decision buttons`, async () => {
    const machine = "workstations@example-project.iam.gserviceaccount.com";
    const lookup = spyOn(api, "lookupMachineCredential").mockResolvedValue({
      ...machineRecord(
        state === "approved" || state === "denied"
          ? { at: "2026-09-27T00:05:00Z", credential_id: null, event: state }
          : null
      ),
      identifiers: [],
      kind: "person_signin_approve",
      lifetime_seconds: null,
      machine_account: machine,
      rules_version: "",
      state,
      thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs",
    });
    const getMachineLogins = spyOn(api, "getMachineLogins").mockResolvedValue([]);
    try {
      await lookUp("Requested");
      expect(screen.getByText(message)).toBeInTheDocument();
      expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Approve" })).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Deny" })).not.toBeInTheDocument();
      expect(screen.queryByText(/^Credential /)).not.toBeInTheDocument();
    } finally {
      cleanup();
      lookup.mockRestore();
      getMachineLogins.mockRestore();
    }
  });
}
