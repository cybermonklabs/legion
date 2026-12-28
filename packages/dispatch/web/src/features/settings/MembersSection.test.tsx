import { expect, spyOn, test } from "bun:test";
import { QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import { frameAndTasks } from "../../__tests__/frames";
import { api, notOfferedYetError } from "../../api/client";
import { DispatchQueryClient } from "../../api/query-client";
import type { Member } from "../../api/types";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { MembersSection } from "./MembersSection";

const EMAIL = "guest@example.com";

test("a member's kind keeps its select and the focus when the read after it meets a server that does not offer members yet", async () => {
  const member: Member = { email: EMAIL, member_kind: "full" };
  const getMe = spyOn(api, "getMe").mockResolvedValue({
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
  });
  const listMembers = spyOn(api, "listMembers").mockResolvedValue({
    items: [member],
    limit: 100,
    offset: 0,
    total: 1,
  });
  const putMember = spyOn(api, "putMember").mockImplementation(async () => {
    await frameAndTasks();
    listMembers.mockRejectedValue(notOfferedYetError());
    return { ...member, member_kind: "restricted" };
  });
  const stopFixup = emulateChromiumFocusFixup();
  const client = new DispatchQueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={client}>
      <main>
        <MembersSection />
      </main>
    </QueryClientProvider>
  );
  try {
    const kind = await screen.findByRole("combobox", { name: `Member kind for ${EMAIL}` });
    await userEvent.setup().selectOptions(kind, "restricted");
    await waitFor(() => expect(putMember).toHaveBeenCalledTimes(1));
    await screen.findByRole("button", { name: "Retry" });
    expect(kind).toBeInTheDocument();
    expect(kind).toHaveFocus();
  } finally {
    view.unmount();
    client.clear();
    stopFixup();
    putMember.mockRestore();
    listMembers.mockRestore();
    getMe.mockRestore();
  }
});
