import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { whoAmIDetailsQuery } from "../../api/queries";
import type { AccessGroup } from "../../api/types";
import { GroupsSection } from "./GroupsSection";

const login = "alice@example.com";
const newOwner = "bob@example.com";
const member = "cal@example.com";
const crew: AccessGroup = {
  members: [member],
  name: "crew",
  not_signed_in: [member],
  owner: login,
};
const ops: AccessGroup = { members: [], name: "ops", not_signed_in: [], owner: newOwner };

/** Mounts Groups with the caller and the group's current server record. */
function renderGroups(memberKind: "full" | "limited" = "full") {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  answerRequests(
    http.get("/api/v1/access-groups", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset") === "1" ? 1 : 0;
      return Response.json({ items: [offset === 0 ? crew : ops], total: 2, limit: 1, offset });
    })
  );
  const spies = {
    identity: spyOn(api, "whoAmIDetails").mockResolvedValue({
      admin: false,
      kind: "user",
      login,
      member_kind: memberKind,
      scopes: ["person", "approve"],
    }),
    list: spyOn(api, "listAccessGroups"),
    put: spyOn(api, "putAccessGroup").mockImplementation(async (name, input) => ({
      members: input.members,
      name,
      not_signed_in: [],
      owner: input.owner ?? login,
    })),
    remove: spyOn(api, "deleteAccessGroup").mockResolvedValue({ value: null }),
  };
  const view = render(
    <QueryClientProvider client={client}>
      <GroupsSection />
    </QueryClientProvider>
  );
  return {
    ...spies,
    client,
    dispose() {
      view.unmount();
      client.clear();
      for (const spy of Object.values(spies)) spy.mockRestore();
    },
  };
}

test("lists group owners and members and marks an email that has not signed in", async () => {
  const page = renderGroups();
  try {
    expect(await screen.findByRole("heading", { name: "Groups" })).toHaveAttribute(
      "id",
      "groups-heading"
    );
    const owned = within(await screen.findByRole("row", { name: /^crew / }));
    expect(owned.getByText(login)).toBeInTheDocument();
    expect(owned.getByText(`${member} (not signed in yet)`)).toBeInTheDocument();
    expect(owned.getByRole("button", { name: "Edit members" })).toBeEnabled();
    expect(
      within(screen.getByRole("row", { name: /^ops / })).queryByRole("button")
    ).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("creates a group with a keyed PUT and refuses invalid or duplicate names before sending", async () => {
  const page = renderGroups();
  const user = userEvent.setup();
  try {
    await screen.findByText(`${member} (not signed in yet)`);
    const field = screen.getByRole("textbox", { name: "Group name" });
    const submit = screen.getByRole("button", { name: "New group" });
    await user.type(field, "Invalid name");
    await user.click(submit);
    expect(page.put).not.toHaveBeenCalled();
    await user.clear(field);
    await user.type(field, "crew");
    await user.click(submit);
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "A group named crew already exists."
    );
    expect(page.put).not.toHaveBeenCalled();
    await user.clear(field);
    await user.type(field, "new-crew");
    await user.type(
      screen.getByRole("textbox", { name: /Member emails/ }),
      `${member}, ${newOwner}`
    );
    await user.click(submit);
    expect(await screen.findByRole("rowheader", { name: "new-crew" })).toBeInTheDocument();
    expect(page.put).toHaveBeenCalledTimes(1);
    expect(page.put).toHaveBeenCalledWith(
      "new-crew",
      { members: [member, newOwner] },
      keyedAttempt
    );
  } finally {
    page.dispose();
  }
});

test("replaces members and transfers ownership with keyed PUTs", async () => {
  const page = renderGroups();
  const user = userEvent.setup();
  try {
    await user.click(await screen.findByRole("button", { name: "Edit members" }));
    const field = screen.getByRole("textbox", { name: "Member emails for crew" });
    expect(field).toHaveValue(member);
    await user.clear(field);
    await user.type(field, newOwner);
    await user.click(screen.getByRole("button", { name: "Save members" }));
    await waitFor(() =>
      expect(screen.queryByText(`${member} (not signed in yet)`)).not.toBeInTheDocument()
    );
    expect(page.put).toHaveBeenNthCalledWith(1, "crew", { members: [newOwner] }, keyedAttempt);
    await user.click(screen.getByRole("button", { name: "Transfer ownership" }));
    await user.type(screen.getByRole("textbox", { name: "New owner email for crew" }), newOwner);
    await user.click(screen.getByRole("button", { name: "Transfer group" }));
    await waitFor(() =>
      expect(screen.queryByRole("button", { name: "Edit members" })).not.toBeInTheDocument()
    );
    expect(page.put).toHaveBeenNthCalledWith(
      2,
      "crew",
      { members: [newOwner], owner: newOwner },
      keyedAttempt
    );
  } finally {
    page.dispose();
  }
});

test("does not delete on cancel and sends a keyed DELETE on confirmation", async () => {
  const page = renderGroups();
  const user = userEvent.setup();
  try {
    const remove = await screen.findByRole("button", { name: "Delete" });
    await user.click(remove);
    let dialog = within(screen.getByRole("dialog", { name: "Delete crew?" }));
    expect(page.remove).not.toHaveBeenCalled();
    await user.click(dialog.getByRole("button", { name: "Cancel" }));
    expect(page.remove).not.toHaveBeenCalled();
    await user.click(remove);
    dialog = within(screen.getByRole("dialog", { name: "Delete crew?" }));
    await user.click(dialog.getByRole("button", { name: "Delete group" }));
    await waitFor(() =>
      expect(screen.queryByRole("rowheader", { name: "crew" })).not.toBeInTheDocument()
    );
    expect(page.remove).toHaveBeenCalledTimes(1);
    expect(page.remove).toHaveBeenCalledWith("crew", keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("removes a deleted group from the list when its DELETE answers no body", async () => {
  const page = renderGroups();
  const user = userEvent.setup();
  page.remove.mockResolvedValueOnce(undefined);
  try {
    await user.click(await screen.findByRole("button", { name: "Delete" }));
    const dialog = within(screen.getByRole("dialog", { name: "Delete crew?" }));
    await user.click(dialog.getByRole("button", { name: "Delete group" }));
    await waitFor(() =>
      expect(screen.queryByRole("rowheader", { name: "crew" })).not.toBeInTheDocument()
    );
    expect(screen.getByRole("rowheader", { name: "ops" })).toBeInTheDocument();
    expect(page.remove).toHaveBeenCalledTimes(1);
    expect(page.remove).toHaveBeenCalledWith("crew", keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("shows a transfer refusal and keeps the current owner", async () => {
  const page = renderGroups();
  const user = userEvent.setup();
  const error = "The new owner must be a full member who has signed in.";
  page.put.mockRejectedValue(new ApiError(400, { code: "OWNER_NOT_ALLOWED", error }));
  try {
    await user.click(await screen.findByRole("button", { name: "Transfer ownership" }));
    await user.type(screen.getByRole("textbox", { name: "New owner email for crew" }), newOwner);
    await user.click(screen.getByRole("button", { name: "Transfer group" }));
    expect(await screen.findByRole("alert")).toHaveTextContent(error);
    expect(screen.getByText(login)).toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("does not show Groups or read its emails for a limited member", async () => {
  const page = renderGroups("limited");
  try {
    await waitFor(() =>
      expect(page.client.getQueryState(whoAmIDetailsQuery().queryKey)?.status).toBe("success")
    );
    expect(screen.queryByRole("heading", { name: "Groups" })).not.toBeInTheDocument();
    expect(page.list).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});
