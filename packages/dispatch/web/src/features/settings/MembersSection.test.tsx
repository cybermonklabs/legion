import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { ApiError, api } from "../../api/client";
import { whoAmIDetailsQuery } from "../../api/queries";
import type { Member } from "../../api/types";
import { MembersSection } from "./MembersSection";

const alice: Member = {
  email: "alice@example.com",
  member_kind: "full",
  signed_in: true,
  passkeys: 0,
};
const bob: Member = {
  email: "bob@example.com",
  member_kind: "limited",
  signed_in: false,
  passkeys: 0,
};

/** Mounts Members with the caller's real permission shape and paged member answers. */
function renderMembers(admin = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const pages: (string | null)[] = [];
  answerRequests(
    http.get("/api/v1/members", ({ request }) => {
      const offset = new URL(request.url).searchParams.get("offset");
      pages.push(offset);
      if (offset === null) return Response.json({ items: [alice], total: 2, limit: 1, offset: 0 });
      if (offset === "1") return Response.json({ items: [bob], total: 2, limit: 1, offset: 1 });
      return Response.json({ code: "INVALID_OFFSET", error: "Wrong offset" }, { status: 400 });
    })
  );
  const identity = spyOn(api, "whoAmIDetails").mockResolvedValue({
    admin,
    kind: "user",
    login: alice.email,
    member_kind: "full",
    scopes: ["person", "approve"],
  });
  const put = spyOn(api, "putMember").mockImplementation(async (email, input) => ({
    email,
    member_kind: input.member_kind,
    signed_in: email === alice.email,
    passkeys: 0,
  }));
  const view = render(
    <QueryClientProvider client={client}>
      <MembersSection />
    </QueryClientProvider>
  );
  return {
    client,
    pages,
    put,
    dispose() {
      view.unmount();
      client.clear();
      identity.mockRestore();
      put.mockRestore();
    },
  };
}

test("lists signed-in and pre-registered members across pages and changes a member's kind", async () => {
  const page = renderMembers();
  const user = userEvent.setup();
  try {
    expect(await screen.findByRole("heading", { name: "Members" })).toHaveAttribute(
      "id",
      "members-heading"
    );
    const bobKind = await screen.findByRole("combobox", { name: `Member kind for ${bob.email}` });
    expect(bobKind).toHaveValue("limited");
    expect(within(bobKind).getByRole("option", { name: "Limited member" })).toBeInTheDocument();
    expect(screen.getByText("Not signed in yet")).toBeInTheDocument();
    expect(screen.getByText("Signed in")).toBeInTheDocument();
    expect(page.pages).toEqual([null, "1"]);
    await user.selectOptions(bobKind, "full");
    await waitFor(() => expect(bobKind).toHaveValue("full"));
    expect(page.put).toHaveBeenCalledTimes(1);
    expect(page.put).toHaveBeenCalledWith(bob.email, { member_kind: "full" }, keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("checks the pre-registration email and sends a keyed PUT for a new address", async () => {
  const page = renderMembers();
  const user = userEvent.setup();
  try {
    await screen.findByText(bob.email);
    const email = screen.getByRole("textbox", { name: "Email to pre-register" });
    const register = screen.getByRole("button", { name: "Pre-register member" });
    await user.type(email, "not-an-email");
    await user.click(register);
    expect(page.put).not.toHaveBeenCalled();
    await user.clear(email);
    await user.type(email, bob.email);
    await user.click(register);
    expect(await screen.findByRole("alert")).toHaveTextContent("This email is already registered.");
    expect(page.put).not.toHaveBeenCalled();
    await user.clear(email);
    await user.type(email, "New@example.com");
    await user.selectOptions(screen.getByRole("combobox", { name: "Kind" }), "full");
    await user.click(register);
    const row = within(await screen.findByRole("row", { name: /^new@example.com / }));
    expect(row.getByText("Not signed in yet")).toBeInTheDocument();
    expect(page.put).toHaveBeenCalledTimes(1);
    expect(page.put).toHaveBeenCalledWith("new@example.com", { member_kind: "full" }, keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("shows a server refusal without changing the displayed kind", async () => {
  const page = renderMembers();
  const user = userEvent.setup();
  const error = "Administrator access is required.";
  page.put.mockRejectedValue(new ApiError(403, { code: "ADMIN_REQUIRED", error }));
  try {
    const kind = await screen.findByRole("combobox", { name: `Member kind for ${bob.email}` });
    await user.selectOptions(kind, "full");
    expect(await screen.findByRole("alert")).toHaveTextContent(error);
    expect(screen.getByRole("button", { name: "Retry" })).toBeInTheDocument();
    expect(kind).toHaveValue("limited");
  } finally {
    page.dispose();
  }
});

test("shows the owner downgrade refusal without Retry and keeps the owner full", async () => {
  const page = renderMembers();
  const user = userEvent.setup();
  const error =
    "Cannot make this member limited. They own projects: CORE and groups: crew. Give these projects or groups to another full member first.";
  page.put.mockRejectedValue(new ApiError(409, { code: "MEMBER_OWNS", error }));
  try {
    const kind = await screen.findByRole("combobox", { name: `Member kind for ${alice.email}` });
    await user.selectOptions(kind, "limited");
    expect(await screen.findByRole("alert")).toHaveTextContent(error);
    expect(screen.queryByRole("button", { name: "Retry" })).not.toBeInTheDocument();
    expect(kind).toHaveValue("full");
    expect(page.put).toHaveBeenCalledTimes(1);
    expect(page.put).toHaveBeenCalledWith(alice.email, { member_kind: "limited" }, keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("does not show Members or request the list for a non-admin", async () => {
  const page = renderMembers(false);
  try {
    await waitFor(() =>
      expect(page.client.getQueryState(whoAmIDetailsQuery().queryKey)?.status).toBe("success")
    );
    expect(screen.queryByRole("heading", { name: "Members" })).not.toBeInTheDocument();
    expect(page.pages).toEqual([]);
  } finally {
    page.dispose();
  }
});
