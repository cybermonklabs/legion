import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";

import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { membersQuery } from "../../api/queries";
import type { Member } from "../../api/types";
import { writesOf } from "../writes/write-store";
import { MembersSection } from "./MembersSection";

const adminEmail = "admin@example.com";
const email = "invited@other.example";
const zeroEmail = "zero@other.example";
const link = "https://dispatch.example/enroll#once-only-secret";
const expires = "2026-12-18T12:00:00Z";

/** Real keyed writes and HTTP answers; only member reads and identity are supplied above transport. */
function membersPage(admin = true) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: adminEmail });
  const members: Member[] = [
    { email, member_kind: "limited", passkeys: 2, signed_in: true },
    { email: zeroEmail, member_kind: "limited", passkeys: 0, signed_in: false },
  ];
  const reads = spyOn(api, "listMembers").mockResolvedValue(members);
  const identity = spyOn(api, "whoAmIDetails").mockResolvedValue({
    admin,
    kind: "user",
    login: adminEmail,
    member_kind: "full",
    scopes: ["person", "approve"],
  });
  const make = spyOn(api, "createPasskeyLink");
  const remove = spyOn(api, "deletePasskeys");
  const requests: Request[] = [];
  answerRequests(
    http.post("/api/v2/members/:email/passkey-links", ({ request }) => {
      requests.push(request);
      return Response.json({ link, expires_at: expires }, { status: 201 });
    }),
    http.delete("/api/v2/members/:email/passkey-set", () => new Response(null, { status: 204 }))
  );
  const tree = () => (
    <QueryClientProvider client={client}>
      <MembersSection />
    </QueryClientProvider>
  );
  let view = render(tree());
  return {
    client,
    make,
    remove,
    reads,
    identity,
    requests,
    unmount: () => view.unmount(),
    remount: () => {
      view = render(tree());
    },
    dispose() {
      view.unmount();
      client.clear();
      for (const spy of [reads, identity, make, remove]) spy.mockRestore();
    },
  };
}

async function memberRow(address = email) {
  return within(await screen.findByRole("row", { name: new RegExp(`^${address} `) }));
}

function cachedAnswers(client: QueryClient): string {
  return JSON.stringify(
    client
      .getMutationCache()
      .getAll()
      .map((mutation) => mutation.state)
  );
}

test("not an admin: page opens with no Members section or passkey actions", async () => {
  const page = membersPage(false);
  try {
    await waitFor(() =>
      expect(page.client.getQueryState(["whoami-details"])?.status).toBe("success")
    );
    expect(screen.queryByRole("heading", { name: "Members" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Passkey link" })).not.toBeInTheDocument();
    expect(page.reads).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("admin: each member row shows a count and only a positive count offers Delete passkeys", async () => {
  const page = membersPage();
  try {
    const positive = await memberRow();
    expect(positive.getByRole("cell", { name: "2" })).toBeInTheDocument();
    expect(positive.getByRole("button", { name: "Delete passkeys" })).toBeInTheDocument();
    const zero = await memberRow(zeroEmail);
    expect(zero.getByRole("cell", { name: "0" })).toBeInTheDocument();
    expect(zero.queryByRole("button", { name: "Delete passkeys" })).not.toBeInTheDocument();
    expect(zero.getByRole("button", { name: "Passkey link" })).toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("idle: a row press holds Passkey link and ignores a same-task second press", async () => {
  const page = membersPage();
  const answer = Promise.withResolvers<Response>();
  answerRequests(http.post("/api/v2/members/:email/passkey-links", () => answer.promise));
  try {
    const button = (await memberRow()).getByRole("button", { name: "Passkey link" });
    act(() => {
      button.click();
      button.click();
    });
    await waitFor(() => expect(page.make).toHaveBeenCalledTimes(1));
    expect(button).toHaveAttribute("aria-disabled", "true");
    expect(page.make).toHaveBeenCalledWith(email, keyedAttempt);
    act(() => button.click());
    expect(page.make).toHaveBeenCalledTimes(1);
    await act(async () =>
      answer.resolve(Response.json({ link, expires_at: expires }, { status: 201 }))
    );
    await screen.findByText(link);
  } finally {
    page.dispose();
  }
});

test("making: 201 shows the link, Copy and its lapse time once", async () => {
  const page = membersPage();
  try {
    await userEvent
      .setup()
      .click((await memberRow()).getByRole("button", { name: "Passkey link" }));
    expect(await screen.findByText(link)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Copy" })).toBeInTheDocument();
    const time = screen.getByText(new Date(expires).toLocaleString());
    expect(time).toHaveAttribute("datetime", expires);
    expect(time.parentElement).toHaveTextContent("Lapses");
    expect(page.requests[0]?.headers.get("Idempotency-Key")).toBeTruthy();
    expect(cachedAnswers(page.client)).toContain(link);
  } finally {
    page.dispose();
  }
});

test("shown: Copy writes the link to the clipboard and says Copied", async () => {
  const page = membersPage();
  const user = userEvent.setup();
  const copy = spyOn(navigator.clipboard, "writeText").mockResolvedValue();
  try {
    await user.click((await memberRow()).getByRole("button", { name: "Passkey link" }));
    await user.click(await screen.findByRole("button", { name: "Copy" }));
    await screen.findByText("Copied");
    expect(copy).toHaveBeenCalledWith(link);
  } finally {
    page.dispose();
    copy.mockRestore();
  }
});

test.each(["closes", "leaves"])(
  "shown: the panel %s, discards cached answers and never recovers the link from reads",
  async (event) => {
    const page = membersPage();
    const user = userEvent.setup();
    const copy = spyOn(navigator.clipboard, "writeText").mockRejectedValue(
      new Error("No clipboard")
    );
    const exec = Object.getOwnPropertyDescriptor(document, "execCommand");
    Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
    try {
      await user.click((await memberRow()).getByRole("button", { name: "Passkey link" }));
      await user.click(await screen.findByRole("button", { name: "Copy" }));
      await screen.findByText(/Copy failed/);
      if (event === "closes") await user.click(screen.getByRole("button", { name: "Close" }));
      else {
        page.unmount();
        page.remount();
      }
      expect(screen.queryByText(link)).not.toBeInTheDocument();
      expect(cachedAnswers(page.client)).not.toContain(link);
      expect(screen.queryByText(/Copy failed/)).not.toBeInTheDocument();
      await act(async () => {
        await page.client.invalidateQueries({ queryKey: membersQuery().queryKey });
      });
      expect(screen.queryByText(link)).not.toBeInTheDocument();
      expect(page.make).toHaveBeenCalledTimes(1);
    } finally {
      page.dispose();
      copy.mockRestore();
      if (exec === undefined) Reflect.deleteProperty(document, "execCommand");
      else Object.defineProperty(document, "execCommand", exec);
    }
  }
);

test("shown: a replacement for the same email discards the previous link and clipboard failure", async () => {
  const page = membersPage();
  const user = userEvent.setup();
  const copy = spyOn(navigator.clipboard, "writeText").mockRejectedValue(new Error("No clipboard"));
  const exec = Object.getOwnPropertyDescriptor(document, "execCommand");
  Object.defineProperty(document, "execCommand", { configurable: true, value: () => false });
  const replacement = "https://dispatch.example/enroll#replacement-secret";
  try {
    const button = (await memberRow()).getByRole("button", { name: "Passkey link" });
    await user.click(button);
    await user.click(await screen.findByRole("button", { name: "Copy" }));
    await screen.findByText(/Copy failed/);
    answerRequests(
      http.post("/api/v2/members/:email/passkey-links", () =>
        Response.json({ link: replacement, expires_at: expires }, { status: 201 })
      )
    );
    await user.click(button);
    await screen.findByText(replacement);
    expect(screen.queryByText(link)).not.toBeInTheDocument();
    expect(screen.queryByText(/Copy failed/)).not.toBeInTheDocument();
    expect(cachedAnswers(page.client)).not.toContain(link);
    await user.click(screen.getByRole("button", { name: "Close" }));
    expect(cachedAnswers(page.client)).not.toContain(replacement);
  } finally {
    page.dispose();
    copy.mockRestore();
    if (exec === undefined) Reflect.deleteProperty(document, "execCommand");
    else Object.defineProperty(document, "execCommand", exec);
  }
});

test.each(["PASSKEY_LINK_NOT_INVITED", "PASSKEY_LINK_WORKSPACE_EMAIL"])(
  "making: 409 %s shows its refusal on that row",
  async (code) => {
    const page = membersPage();
    answerRequests(
      http.post("/api/v2/members/:email/passkey-links", () =>
        Response.json({ code, error: "Cannot make this link" }, { status: 409 })
      )
    );
    try {
      const row = await memberRow();
      await userEvent.setup().click(row.getByRole("button", { name: "Passkey link" }));
      expect(await row.findByRole("alert")).toHaveTextContent("Cannot make this link");
      expect((await memberRow(zeroEmail)).queryByRole("alert")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
    } finally {
      page.dispose();
    }
  }
);

test.each(["KEY_COMMITTED", "ANSWER_NOT_KEPT"])(
  "making: %s is null success with the lost-answer warning, not an error",
  async (code) => {
    const page = membersPage();
    answerRequests(
      http.post("/api/v2/members/:email/passkey-links", () =>
        Response.json(
          { code, error: "Answer lost" },
          code === "KEY_COMMITTED"
            ? { status: 409 }
            : { status: 201, headers: { "Idempotency-Replayed": "?1" } }
        )
      )
    );
    try {
      await userEvent
        .setup()
        .click((await memberRow()).getByRole("button", { name: "Passkey link" }));
      expect(await screen.findByRole("status")).toHaveTextContent(
        "A link was made but its answer was lost. A new link ends it."
      );
      expect(screen.queryByRole("alert")).not.toBeInTheDocument();
      expect(screen.queryByRole("button", { name: "Copy" })).not.toBeInTheDocument();
      const mutation = page.client
        .getMutationCache()
        .getAll()
        .find((entry) => entry.options.mutationKey?.[0] === "member-passkey-link");
      expect(mutation?.state.status).toBe("success");
      expect(mutation?.state.data).toBeNull();
      expect(writesOf(page.client).rows()).toEqual([]);
    } finally {
      page.dispose();
    }
  }
);

test("idle: the standalone invited-email field sends the same keyed link write without a member row", async () => {
  const page = membersPage();
  try {
    const user = userEvent.setup();
    await memberRow();
    const field = screen.getByRole("textbox", { name: "Invited email" });
    await user.type(field, "New@other.example");
    const form = field.closest("form");
    if (form === null) throw new Error("Invited email has no form");
    await user.click(within(form).getByRole("button", { name: "Passkey link" }));
    await screen.findByText(link);
    expect(page.make).toHaveBeenCalledWith("new@other.example", keyedAttempt);
    expect(screen.queryByRole("row", { name: /^new@other.example / })).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("idle: Delete passkeys opens a confirmation before sending anything", async () => {
  const page = membersPage();
  try {
    await userEvent
      .setup()
      .click((await memberRow()).getByRole("button", { name: "Delete passkeys" }));
    expect(await screen.findByRole("dialog", { name: "Delete passkeys?" })).toHaveTextContent(
      email
    );
    expect(page.remove).not.toHaveBeenCalled();
  } finally {
    page.dispose();
  }
});

test("confirming: confirmed deletion waits for the answer, ignores double confirmation and sets count to zero", async () => {
  const page = membersPage();
  const answer = Promise.withResolvers<Response>();
  answerRequests(http.delete("/api/v2/members/:email/passkey-set", () => answer.promise));
  try {
    await userEvent
      .setup()
      .click((await memberRow()).getByRole("button", { name: "Delete passkeys" }));
    const dialog = within(screen.getByRole("dialog", { name: "Delete passkeys?" }));
    const yes = dialog.getByRole("button", { name: "Delete passkeys" });
    act(() => {
      yes.click();
      yes.click();
    });
    await waitFor(() => expect(page.remove).toHaveBeenCalledTimes(1));
    expect((await memberRow()).getByRole("cell", { name: "2" })).toBeInTheDocument();
    await act(async () => answer.resolve(new Response(null, { status: 204 })));
    const row = await memberRow();
    await row.findByRole("cell", { name: "0" });
    expect(row.queryByRole("button", { name: "Delete passkeys" })).not.toBeInTheDocument();
    expect(page.remove).toHaveBeenCalledWith(email, keyedAttempt);
  } finally {
    page.dispose();
  }
});

test("confirming: cancelled deletion sends nothing and keeps the count", async () => {
  const page = membersPage();
  try {
    const user = userEvent.setup();
    await user.click((await memberRow()).getByRole("button", { name: "Delete passkeys" }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Delete passkeys?" })).getByRole("button", {
        name: "Cancel",
      })
    );
    expect(page.remove).not.toHaveBeenCalled();
    expect((await memberRow()).getByRole("cell", { name: "2" })).toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("deleting: a refusal stays on its member row and keeps the count", async () => {
  const page = membersPage();
  answerRequests(
    http.delete("/api/v2/members/:email/passkey-set", () =>
      Response.json({ code: "ADMIN_REQUIRED", error: "Administrator required" }, { status: 403 })
    )
  );
  try {
    const user = userEvent.setup();
    const row = await memberRow();
    await user.click(row.getByRole("button", { name: "Delete passkeys" }));
    await user.click(
      within(screen.getByRole("dialog", { name: "Delete passkeys?" })).getByRole("button", {
        name: "Delete passkeys",
      })
    );
    expect(await row.findByRole("alert")).toHaveTextContent("Administrator required");
    expect(row.getByRole("cell", { name: "2" })).toBeInTheDocument();
    expect((await memberRow(zeroEmail)).queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});

test("leaving while a link write is out discards its eventual secret answer too", async () => {
  const page = membersPage();
  const answer = Promise.withResolvers<Response>();
  answerRequests(http.post("/api/v2/members/:email/passkey-links", () => answer.promise));
  try {
    await userEvent
      .setup()
      .click((await memberRow()).getByRole("button", { name: "Passkey link" }));
    await waitFor(() => expect(page.make).toHaveBeenCalledTimes(1));
    page.unmount();
    await act(async () => {
      answer.resolve(Response.json({ link, expires_at: expires }, { status: 201 }));
      await page.make.mock.results[0]?.value;
    });
    expect(cachedAnswers(page.client)).not.toContain(link);
    page.remount();
    await memberRow();
    expect(screen.queryByText(link)).not.toBeInTheDocument();
  } finally {
    page.dispose();
  }
});
