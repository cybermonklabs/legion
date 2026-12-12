import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { whoAmIQuery } from "../../api/queries";
import type { AccessGroup, ProjectAccess, ProjectAgentToken } from "../../api/types";
import { ProjectAccessPanel } from "./ProjectAccessPanel";

const project = "CORE";
const owner = "alice@example.com";
const person = "carol@example.com";
const newPerson = "new@example.com";
const newOwner = "bob@example.com";

const access: ProjectAccess = {
  groups: ["crew"],
  not_signed_in: [person],
  owner,
  people: [person],
  project,
  slack_channels: [],
  slack_channels_changed_at: null,
  visibility: "public",
};

const ops: AccessGroup = { members: [], name: "ops", not_signed_in: [], owner };
const token: ProjectAgentToken = {
  created_at: "2026-10-03T12:00:00Z",
  id: "11111111-1111-1111-1111-111111111111",
  last_used_at: "2026-10-03T12:30:00Z",
  name: "builder",
  person,
  prefix: "AbCdEf12",
  projects: [project],
  scopes: ["person"],
};
const earlierToken = {
  ...token,
  name: "earlier token",
  id: "22222222-2222-2222-2222-222222222222",
};

/** Mounts the panel with the shell already signed in. Each spy is restored after the render. */
function renderPanel(
  login = owner,
  memberKind: "full" | "limited" = "full",
  twoTokenPages = false
) {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  queryClient.setQueryData(whoAmIQuery().queryKey, { event_head: "0", kind: "user", login });
  answerRequests(
    http.get("/api/v1/projects/:key/access/tokens", ({ request }) => {
      if (!twoTokenPages) return Response.json({ items: [token], total: 1, limit: 100, offset: 0 });
      const offset = new URL(request.url).searchParams.get("offset") === "1" ? 1 : 0;
      return Response.json({
        items: [offset === 0 ? token : earlierToken],
        total: 2,
        limit: 1,
        offset,
      });
    })
  );
  const spies = {
    addGroup: spyOn(api, "addProjectAccessGroup").mockResolvedValue({
      ...access,
      groups: ["crew", "ops"],
    }),
    addPerson: spyOn(api, "addProjectAccessPerson").mockResolvedValue({
      ...access,
      people: [person, newPerson],
    }),
    listGroups: spyOn(api, "listAccessGroups").mockResolvedValue([{ ...ops, name: "crew" }, ops]),
    listTokens: spyOn(api, "listProjectAccessTokens"),
    read: spyOn(api, "getProjectAccess").mockResolvedValue(access),
    removeGroup: spyOn(api, "removeProjectAccessGroup").mockResolvedValue({
      ...access,
      groups: ["ops"],
    }),
    removePerson: spyOn(api, "removeProjectAccessPerson").mockResolvedValue({
      ...access,
      not_signed_in: [],
      people: [newPerson],
    }),
    revoke: spyOn(api, "revokeProjectAccessToken").mockResolvedValue({ value: null }),
    transfer: spyOn(api, "patchProjectAccess").mockResolvedValue({ ...access, owner: newOwner }),
    whoami: spyOn(api, "whoAmIDetails").mockResolvedValue({
      admin: false,
      kind: "user",
      login,
      member_kind: memberKind,
      scopes: ["person", "approve"],
    }),
  };
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={queryClient}>
        <ProjectAccessPanel project={project} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    ...spies,
    dispose() {
      view.unmount();
      queryClient.clear();
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
  };
}

const bounds = expect.objectContaining({ key: expect.any(String), login: owner });

test("the owner adds and removes people while visibility stays disabled", async () => {
  const panel = renderPanel();
  const user = userEvent.setup();
  try {
    expect(await screen.findByText(owner)).toBeInTheDocument();
    const people = within(screen.getByRole("region", { name: "People on the access list" }));
    expect(people.getByText(person)).toBeInTheDocument();
    expect(people.getByText("Not signed in yet")).toBeInTheDocument();
    const visibility = screen.getByRole("switch", { name: "Private project" });
    expect(visibility).toBeDisabled();
    expect(visibility).toHaveAttribute("aria-checked", "false");
    expect(visibility).toHaveAccessibleDescription("Private projects are not available yet.");
    await user.click(visibility);
    expect(panel.transfer).not.toHaveBeenCalled();

    await waitFor(() =>
      expect(people.getByRole("textbox", { name: "Add a person" })).toBeEnabled()
    );
    await user.type(people.getByRole("textbox", { name: "Add a person" }), newPerson);
    await user.click(people.getByRole("button", { name: "Add person" }));
    expect(await people.findByText(newPerson)).toBeInTheDocument();
    expect(panel.addPerson).toHaveBeenCalledTimes(1);
    expect(panel.addPerson).toHaveBeenCalledWith(project, newPerson, bounds);
    await user.click(people.getByRole("button", { name: `Remove ${person}` }));
    await waitFor(() => expect(people.queryByText(person)).not.toBeInTheDocument());
    expect(panel.removePerson).toHaveBeenCalledTimes(1);
    expect(panel.removePerson).toHaveBeenCalledWith(project, person, bounds);
  } finally {
    panel.dispose();
  }
});

test("the group picker excludes groups already listed and submits add and remove", async () => {
  const panel = renderPanel();
  const user = userEvent.setup();
  try {
    const groups = within(await screen.findByRole("region", { name: "Groups on the access list" }));
    expect(await groups.findByRole("link", { name: "Manage groups in Settings" })).toHaveAttribute(
      "href",
      "/settings#groups-heading"
    );
    await groups.findByRole("option", { name: "ops" });
    expect(groups.queryByRole("option", { name: "crew" })).not.toBeInTheDocument();
    await user.selectOptions(groups.getByRole("combobox", { name: "Add a group" }), "ops");
    await user.click(groups.getByRole("button", { name: "Add group" }));
    expect(await groups.findByRole("button", { name: "Remove ops" })).toBeEnabled();
    expect(panel.addGroup).toHaveBeenCalledTimes(1);
    expect(panel.addGroup).toHaveBeenCalledWith(project, "ops", bounds);
    await user.click(groups.getByRole("button", { name: "Remove crew" }));
    expect(await groups.findByRole("option", { name: "crew" })).toBeInTheDocument();
    expect(groups.queryByRole("button", { name: "Remove crew" })).not.toBeInTheDocument();
    expect(panel.removeGroup).toHaveBeenCalledTimes(1);
    expect(panel.removeGroup).toHaveBeenCalledWith(project, "crew", bounds);
  } finally {
    panel.dispose();
  }
});

test("the owner confirms token revocation and transfer before either write is sent", async () => {
  const panel = renderPanel();
  const user = userEvent.setup();
  try {
    const tokens = within(await screen.findByRole("region", { name: "Personal tokens" }));
    expect(await tokens.findByText(token.name)).toBeInTheDocument();
    expect(tokens.getByText(token.person)).toBeInTheDocument();
    expect(tokens.getByText(token.prefix)).toBeInTheDocument();
    expect(tokens.getByText("Last used:").nextElementSibling?.firstElementChild).toHaveAttribute(
      "datetime",
      token.last_used_at
    );
    expect(panel.listTokens).toHaveBeenCalledWith(project);
    const revoke = () =>
      user.click(tokens.getByRole("button", { name: `Revoke ${token.name} (${token.prefix})` }));
    await revoke();
    const revokeDialog = within(screen.getByRole("dialog", { name: "Revoke personal token?" }));
    expect(revokeDialog.getByText(/not only for this project/)).toBeInTheDocument();
    expect(panel.revoke).not.toHaveBeenCalled();
    await user.click(revokeDialog.getByRole("button", { name: "Cancel" }));
    expect(panel.revoke).not.toHaveBeenCalled();
    await revoke();
    await user.click(screen.getByRole("button", { name: "Revoke token" }));
    expect(await tokens.findByText("No personal tokens list this project.")).toBeInTheDocument();
    expect(panel.revoke).toHaveBeenCalledTimes(1);
    expect(panel.revoke).toHaveBeenCalledWith(project, token.id, bounds);

    await user.type(screen.getByRole("textbox", { name: "Give this project to" }), newOwner);
    await user.click(screen.getByRole("button", { name: "Transfer ownership" }));
    const transferDialog = within(
      screen.getByRole("dialog", { name: "Transfer project ownership?" })
    );
    expect(panel.transfer).not.toHaveBeenCalled();
    await user.click(transferDialog.getByRole("button", { name: "Transfer ownership" }));
    expect(
      await screen.findByText(`Only ${newOwner}, the project's owner, changes who may see it.`)
    ).toBeInTheDocument();
    expect(panel.transfer).toHaveBeenCalledTimes(1);
    expect(panel.transfer).toHaveBeenCalledWith(project, { owner: newOwner }, bounds);
    expect(screen.queryByRole("region", { name: "Personal tokens" })).not.toBeInTheDocument();
    expect(panel.listTokens).toHaveBeenCalledTimes(1);
  } finally {
    panel.dispose();
  }
});

test("a revoked token leaves the list when its DELETE answers no body", async () => {
  const panel = renderPanel();
  const user = userEvent.setup();
  panel.revoke.mockResolvedValueOnce(undefined);
  try {
    const tokens = within(await screen.findByRole("region", { name: "Personal tokens" }));
    await user.click(
      await tokens.findByRole("button", { name: `Revoke ${token.name} (${token.prefix})` })
    );
    await user.click(screen.getByRole("button", { name: "Revoke token" }));
    expect(await tokens.findByText("No personal tokens list this project.")).toBeInTheDocument();
    expect(tokens.queryByText(token.name)).not.toBeInTheDocument();
    expect(panel.revoke).toHaveBeenCalledTimes(1);
    expect(panel.revoke).toHaveBeenCalledWith(project, token.id, bounds);
  } finally {
    panel.dispose();
  }
});

test("the access tab shows project tokens from both pages", async () => {
  const panel = renderPanel(owner, "full", true);
  try {
    const tokens = within(await screen.findByRole("region", { name: "Personal tokens" }));
    expect(await tokens.findByText(token.name)).toBeInTheDocument();
    expect(tokens.getByText(earlierToken.name)).toBeInTheDocument();
  } finally {
    panel.dispose();
  }
});

test.each(["full", "limited"] as const)(
  "a %s non-owner sees read-only access and never requests tokens",
  async (memberKind) => {
    const panel = renderPanel(person, memberKind);
    const user = userEvent.setup();
    try {
      expect(
        await screen.findByText(`Only ${owner}, the project's owner, changes who may see it.`)
      ).toBeInTheDocument();
      expect(screen.getByText(person)).toBeInTheDocument();
      expect(screen.getByText("crew")).toBeInTheDocument();
      const picker = screen.queryByRole("combobox", { name: "Add a group" });
      if (memberKind === "limited") {
        expect(picker).not.toBeInTheDocument();
        expect(screen.queryByRole("button", { name: "Add group" })).not.toBeInTheDocument();
        expect(panel.listGroups).not.toHaveBeenCalled();
      } else {
        expect(picker).toBeDisabled();
        expect(screen.getByRole("button", { name: "Add group" })).toBeDisabled();
      }
      for (const button of screen.getAllByRole("button")) {
        expect(button).toBeDisabled();
        await user.click(button);
      }
      for (const field of screen.getAllByRole("textbox")) expect(field).toBeDisabled();
      expect(screen.getByRole("switch", { name: "Private project" })).toBeDisabled();
      expect(screen.queryByRole("region", { name: "Personal tokens" })).not.toBeInTheDocument();
      expect(panel.listTokens).not.toHaveBeenCalled();
      expect(panel.addPerson).not.toHaveBeenCalled();
      expect(panel.removePerson).not.toHaveBeenCalled();
      expect(panel.addGroup).not.toHaveBeenCalled();
      expect(panel.removeGroup).not.toHaveBeenCalled();
      expect(panel.revoke).not.toHaveBeenCalled();
      expect(panel.transfer).not.toHaveBeenCalled();
    } finally {
      panel.dispose();
    }
  }
);

test("a refused add shows Dispatch's reason and keeps the email in the form", async () => {
  const panel = renderPanel();
  const user = userEvent.setup();
  const error = "This project's access list is full.";
  panel.addPerson.mockRejectedValue(new ApiError(409, { code: "ACCESS_LIST_FULL", error }));
  try {
    const field = await screen.findByRole("textbox", { name: "Add a person" });
    await waitFor(() => expect(field).toBeEnabled());
    await user.type(field, newPerson);
    await user.click(screen.getByRole("button", { name: "Add person" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(error);
    expect(field).toHaveValue(newPerson);
    expect(screen.queryByText(newPerson)).not.toBeInTheDocument();
  } finally {
    panel.dispose();
  }
});
