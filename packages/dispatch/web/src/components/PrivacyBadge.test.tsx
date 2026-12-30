import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";

import { onFakeClock, tick } from "../__tests__/fake-clock";
import { api } from "../api/client";
import type { ProjectAccess, ProjectRunning } from "../api/types";
import { NoTooltips } from "../features/issue-page/NoTooltips";
import { PrivacyBadge } from "./PrivacyBadge";

const open: ProjectAccess = {
  groups: [],
  not_signed_in: [],
  owner: "owner@example.com",
  people: [],
  project: "CORE",
  slack_channels: [],
  slack_channels_changed_at: null,
  visibility: "public",
};
const closed: ProjectAccess = { ...open, visibility: "private" };
const going: ProjectAccess = {
  ...closed,
  closing: { clicked_at: "2026-12-30T10:00:00Z", missing: [] },
};
const agent = { machine: "ada-box", session: "ses-1", title: "Compare sorters" };

async function onBadge(
  first: ProjectAccess,
  body: (reads: {
    count: () => number;
    answer: (next: ProjectAccess | Error) => void;
  }) => Promise<void>,
  onIssuePage = false
): Promise<void> {
  const read = spyOn(api, "getProjectAccess").mockResolvedValue(first);
  const badge = <PrivacyBadge project="CORE" />;
  await onFakeClock(async () => {
    const view = render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        {onIssuePage ? <NoTooltips>{badge}</NoTooltips> : badge}
      </QueryClientProvider>
    );
    try {
      await tick(0);
      await body({
        answer: (next) =>
          next instanceof Error ? read.mockRejectedValue(next) : read.mockResolvedValue(next),
        count: () => read.mock.calls.length,
      });
    } finally {
      view.unmount();
      read.mockRestore();
    }
  });
}

test("an open page's badge changes its word by itself, and is asked for no more once nothing can change", async () => {
  await onBadge(going, async ({ answer, count }) => {
    expect(screen.getByText("Going private")).toBeInTheDocument();
    answer(new Error("Dispatch restarts"));
    await tick(10_000);
    expect(screen.getByText("Going private")).toBeInTheDocument();
    answer(closed);
    await tick(10_000);
    expect(screen.getByText("Private")).toBeInTheDocument();
    expect(screen.queryByText("Going private")).toBeNull();
    const reads = count();
    await tick(60_000, 10_000);
    expect(count()).toBe(reads);
  });
});

test("a public project has no badge and is read once", async () => {
  await onBadge(open, async ({ count }) => {
    expect(document.body).toHaveTextContent("");
    await tick(60_000, 10_000);
    expect(count()).toBe(1);
  });
});

test.each<[string, ProjectRunning, number]>([
  ["an agent still runs", { agents: [agent], more: 0, unread: false }, 3],
  ["the agents could not be read", { agents: [], more: 0, unread: true }, 3],
  ["no agent runs", { agents: [], more: 0, unread: false }, 1],
])("a private project is read each 10 seconds while %s", async (_name, running, reads) => {
  await onBadge({ ...closed, running }, async ({ count }) => {
    expect(screen.getByText("Private")).toBeInTheDocument();
    await tick(20_000);
    expect(count()).toBe(reads);
  });
});

test("on the issue page the badge is marked as the page's own words", async () => {
  await onBadge(
    going,
    async () => {
      expect(screen.getByText("Going private")).toHaveAttribute("data-page-chrome");
    },
    true
  );
});
