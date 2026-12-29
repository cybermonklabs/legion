import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, cleanup, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { quietConsoleError } from "../../__tests__/act-warnings";
import { api } from "../../api/client";
import * as push from "../push/browser-push";
import * as resilience from "../shell/DeploymentResilience";
import { SettingsPage } from "./SettingsPage";

const code = Promise.withResolvers<never>();
const deviceQuery = push.pushDeviceQuery;
const spies = [
  spyOn(resilience, "importWhenOnline").mockImplementation(() => code.promise),
  quietConsoleError(),
  spyOn(api, "getMe").mockResolvedValue({
    admin: true,
    cut: null,
    kind: "user",
    member_kind: "full",
    person: "alice",
    project: null,
    project_scope: null,
    scopes: [],
    service: null,
    session: null,
    sign_in_required: false,
  }),
  spyOn(api, "getCredentialCapabilities").mockResolvedValue({
    dispatch_sign_in: false,
    machine_code_page: false,
  }),
  spyOn(api, "getCredentialPending").mockResolvedValue(null),
  spyOn(api, "getDeliverySettings").mockResolvedValue(null),
  spyOn(api, "getLegionDaemon").mockResolvedValue(null),
  spyOn(api, "getPushPublicKey").mockResolvedValue({ public_key: null }),
  spyOn(push, "pushDeviceQuery").mockImplementation((login) => ({
    ...deviceQuery(login),
    queryFn: async () => ({ subscription: null, on: false }),
  })),
  spyOn(api, "getSignIns").mockResolvedValue({ signins: [] }),
  spyOn(api, "listAgentTokens").mockResolvedValue([]),
  spyOn(api, "listArchitectureSources").mockResolvedValue([]),
  spyOn(api, "listProjectDefaultAssignees").mockResolvedValue([]),
  spyOn(api, "listProjects").mockResolvedValue([]),
  spyOn(api, "whoAmI").mockResolvedValue({ event_head: "0", kind: "user", login: "alice" }),
];

afterEach(() => {
  cleanup();
  for (const spy of spies) spy.mockRestore();
});

test("a Members section whose code does not load says so in its own place, and the other sections and a typed project key stay", async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <SettingsPage />
      </QueryClientProvider>
    </MemoryRouter>
  );
  const key = await screen.findByLabelText("Key");
  await userEvent.setup().type(key, "NEWKEY");
  const headings = () => screen.getAllByRole("heading", { level: 2 }).map((at) => at.textContent);
  await screen.findByRole("heading", { name: "Agent tokens" });
  const before = headings();
  expect(resilience.importWhenOnline).toHaveBeenCalledTimes(1);

  await act(async () => {
    code.reject(new TypeError("Failed to fetch dynamically imported module"));
    await code.promise.catch(() => undefined);
  });

  const alert = await screen.findByRole("alert");
  expect(alert).toHaveTextContent("Something went wrong in the Members section.");
  expect(within(alert).getByRole("button", { name: "Reload Dispatch" })).toBeVisible();
  expect(screen.getByLabelText("Key")).toBe(key);
  expect(key).toHaveValue("NEWKEY");
  const [projects, ...others] = before;
  expect(headings()).toEqual([projects, "Something went wrong in the Members section.", ...others]);
});
