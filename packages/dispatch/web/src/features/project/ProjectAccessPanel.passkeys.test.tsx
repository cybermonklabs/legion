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

test.each([owner, "reader@example.com"])(
  "each listed person shows the access read's count, zero included, for %s without Invite or Reset",
  async (login) => {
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
    const spies = [
      spyOn(api, "getProjectAccess").mockResolvedValue(access),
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
    try {
      const people = within(
        await screen.findByRole("region", { name: "People on the access list" })
      );
      for (const [email, words] of [
        [positive, "3 passkeys"],
        [single, "1 passkey"],
        [zero, "0 passkeys"],
      ] as const) {
        const row = people.getByText(email).closest("li");
        if (row === null) throw new Error("Person has no access row");
        expect(within(row).getByText(words, { exact: true })).toBeInTheDocument();
      }
      expect(
        screen.queryByRole("button", { name: /Invite|Reset|Passkey link|Delete passkeys/ })
      ).not.toBeInTheDocument();
    } finally {
      view.unmount();
      client.clear();
      for (const spy of spies) spy.mockRestore();
    }
  }
);
