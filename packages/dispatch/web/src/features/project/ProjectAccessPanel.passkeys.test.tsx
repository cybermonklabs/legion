import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { ProjectAccess } from "../../api/types";
import { ProjectAccessPanel } from "./ProjectAccessPanel";

const owner = "owner@example.com";
const positive = "positive@other.example";
const single = "single@other.example";
const zero = "zero@other.example";

const access: ProjectAccess = {
  project: "CORE",
  owner,
  visibility: "public",
  people: [positive, single, zero],
  groups: [],
  not_signed_in: [zero],
  passkeys: { [positive]: 3, [single]: 1, [zero]: 0 },
  slack_channels: [],
  slack_channels_changed_at: null,
};

/** Render the panel over one access answer, read as `login`; the returned function cleans up. */
function renderAccess(answer: ProjectAccess, login: string): () => void {
  const spies = [
    spyOn(api, "getProjectAccess").mockResolvedValue(answer),
    spyOn(api, "whoAmIDetails").mockResolvedValue({
      admin: false,
      kind: "user",
      login,
      member_kind: "full",
      scopes: ["person", "approve"],
    }),
    spyOn(api, "listAccessGroups").mockResolvedValue([]),
    spyOn(api, "listProjectAccessTokens").mockResolvedValue([]),
  ];
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <ProjectAccessPanel project="CORE" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return () => {
    view.unmount();
    client.clear();
    for (const spy of spies) spy.mockRestore();
  };
}

async function personRow(email: string): Promise<HTMLElement> {
  const people = within(await screen.findByRole("region", { name: "People on the access list" }));
  const row = people.getByText(email).closest("li");
  if (row === null) throw new Error("Person has no access row");
  return row;
}

test.each([owner, "reader@example.com"])(
  "each listed person shows the access read's count, zero included, for %s without Invite or Reset",
  async (login) => {
    const cleanup = renderAccess(access, login);
    try {
      for (const [email, words] of [
        [positive, "3 passkeys"],
        [single, "1 passkey"],
        [zero, "0 passkeys"],
      ] as const) {
        expect(
          within(await personRow(email)).getByText(words, { exact: true })
        ).toBeInTheDocument();
      }
      expect(
        screen.queryByRole("button", { name: /Invite|Reset|Passkey link|Delete passkeys/ })
      ).not.toBeInTheDocument();
    } finally {
      cleanup();
    }
  }
);

test("an older process's access answer, which carries no counts while a release rolls, shows no count", async () => {
  const { passkeys: _omitted, ...older } = access;
  const cleanup = renderAccess(older as ProjectAccess, owner);
  try {
    for (const email of [positive, single, zero]) {
      expect(within(await personRow(email)).queryByText(/passkey/)).not.toBeInTheDocument();
    }
  } finally {
    cleanup();
  }
});
