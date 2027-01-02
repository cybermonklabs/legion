import { afterEach, expect, spyOn, test } from "bun:test";
import type { Artifact, IssueDetails } from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { userPreferenceStorageKey } from "../../hooks/userPreference";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { artifact, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { readRecents, recordRecent, useRecordRecents } from "./recents";

const shell = { draws: 0 };

function Shell(): ReactNode {
  shell.draws += 1;
  useRecordRecents();
  return null;
}

afterEach(() => {
  shell.draws = 0;
  window.localStorage.removeItem(userPreferenceStorageKey("alice", "search.recents"));
});

function renderShell(path: string, seed: (queryClient: QueryClient) => void) {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(queryClient);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <Shell />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    done: () => {
      view.unmount();
      queryClient.clear();
    },
    queryClient,
  };
}

function version(number: number) {
  return {
    authors: [{ id: "alice", kind: "user" as const }],
    created_at: `2026-11-05T0${number}:00:00Z`,
    named: false,
    number,
    size: 10,
    summary: null,
  };
}

// If this test fails because it is brittle, delete it.
test("a new answer of the issue read draws the shell again only when it brings a new title", async () => {
  const issue = issueDetails();
  const key = issueQuery(issue.key).queryKey;
  const page = renderShell(buildIssuePath({ key: issue.key, kind: "issue" }), (queryClient) =>
    queryClient.setQueryData(key, issue)
  );
  try {
    await waitFor(() => expect(readRecents("alice")[0]?.label).toBe(`${issue.key} ${issue.title}`));
    const drawn = shell.draws;

    const versioned: IssueDetails = {
      ...issue,
      artifacts: (issue.artifacts ?? []).map((each) => ({ ...each, versions: [version(1)] })),
      last_seq: issue.last_seq + 1,
      updated_at: "2026-11-05T00:01:00Z",
    };
    act(() => {
      page.queryClient.setQueryData(key, versioned);
    });
    expect(shell.draws, "an answer with the same title draws no shell").toBe(drawn);

    act(() => {
      page.queryClient.setQueryData(key, {
        ...versioned,
        title: "The title the issue took",
        updated_at: "2026-11-05T00:02:00Z",
      });
    });
    expect(shell.draws).toBeGreaterThan(drawn);
    await waitFor(() =>
      expect(readRecents("alice")[0]?.label).toBe(`${issue.key} The title the issue took`)
    );
  } finally {
    page.done();
  }
});

// If this test fails because it is brittle, delete it.
test("a new answer of a project document's read draws the shell again only when it brings a new name", async () => {
  const notes: Artifact = {
    ...artifact("artifact-notes", "notes"),
    issue_key: null,
    name: "Notes",
  };
  const route = { kind: "document" as const, project: "CORE", slug: "notes" };
  const key = projectArtifactQuery(route).queryKey;
  const page = renderShell(buildProjectPath(route), (queryClient) =>
    queryClient.setQueryData(key, notes)
  );
  try {
    await waitFor(() => expect(readRecents("alice")[0]?.label).toBe("Notes"));
    const drawn = shell.draws;

    act(() => {
      page.queryClient.setQueryData(key, { ...notes, versions: [version(1)] });
    });
    expect(shell.draws, "an answer with the same name draws no shell").toBe(drawn);

    act(() => {
      page.queryClient.setQueryData(key, {
        ...notes,
        name: "Meeting notes",
        versions: [version(1)],
      });
    });
    expect(shell.draws).toBeGreaterThan(drawn);
    await waitFor(() => expect(readRecents("alice")[0]?.label).toBe("Meeting notes"));
  } finally {
    page.done();
  }
});

test("a Threads address the tree draws records its issue's page, and one today's page refuses records nothing", async () => {
  const issue = issueDetails();
  const path = `/issues/${issue.key}/threads/4c9f3e12-1111-4222-8333-444444444444`;
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const ruled = renderShell(path, (queryClient) =>
    queryClient.setQueryData(issueQuery(issue.key).queryKey, issue)
  );
  try {
    await waitFor(() =>
      expect(readRecents("alice")).toEqual([
        { label: `${issue.key} ${issue.title}`, path: `/issues/${issue.key}` },
      ])
    );
  } finally {
    ruled.done();
  }

  window.localStorage.removeItem(userPreferenceStorageKey("alice", "search.recents"));
  window.localStorage.setItem("dispatch.conversation.page:alice", "today");
  const refused = renderShell(path, (queryClient) =>
    queryClient.setQueryData(issueQuery(issue.key).queryKey, issue)
  );
  try {
    await act(async () => {});
    expect(readRecents("alice")).toEqual([]);
  } finally {
    refused.done();
  }
});

function holdIssueRead() {
  const read = Promise.withResolvers<IssueDetails>();
  const getIssue = spyOn(api, "getIssue").mockImplementation(() => read.promise);
  return { getIssue, read };
}

type HeldRead = ReturnType<typeof holdIssueRead>["read"];

async function recordedWhileHeld(path: string): Promise<unknown> {
  const held = holdIssueRead();
  const page = renderShell(path, () => {});
  try {
    await waitFor(() => expect(held.getIssue).toHaveBeenCalled());
    await act(async () => {});
    return readRecents("alice");
  } finally {
    page.done();
    held.getIssue.mockRestore();
    window.localStorage.removeItem(userPreferenceStorageKey("alice", "search.recents"));
  }
}

test("a plain Threads address read cold records its issue only once the issue read answers and the rule draws Threads there; a refused or failed read records nothing", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const top = issueDetails();
  const child: IssueDetails = { ...top, parent: "CORE-0" };
  const path = `/issues/${top.key}/threads`;
  const outcomes: Record<string, unknown> = {};
  for (const [name, settle] of [
    ["no parent", (read: HeldRead) => read.resolve(top)],
    ["a child", (read: HeldRead) => read.resolve(child)],
    ["a failed read", (read: HeldRead) => read.reject(new Error("the read failed"))],
  ] as const) {
    const held = holdIssueRead();
    const page = renderShell(path, () => {});
    try {
      await waitFor(() => expect(held.getIssue).toHaveBeenCalled());
      await act(async () => {});
      const before = readRecents("alice");
      await act(async () => {
        settle(held.read);
        await held.read.promise.catch(() => undefined);
      });
      await act(async () => {});
      outcomes[name] = { after: readRecents("alice"), before };
    } finally {
      page.done();
      held.getIssue.mockRestore();
      window.localStorage.removeItem(userPreferenceStorageKey("alice", "search.recents"));
    }
  }
  expect(outcomes).toEqual({
    "a child": { after: [], before: [] },
    "a failed read": { after: [], before: [] },
    "no parent": {
      after: [{ label: `${top.key} ${top.title}`, path: `/issues/${top.key}` }],
      before: [],
    },
  });
});

test("an issue's page, and a Threads address behind ?threads=1, record the issue before its read answers", async () => {
  window.localStorage.removeItem("dispatch.conversation.page:alice");
  const key = issueDetails().key;
  const recorded = [{ label: key, path: `/issues/${key}` }];
  expect({
    issue: await recordedWhileHeld(`/issues/${key}`),
    threads: await recordedWhileHeld(`/issues/${key}/threads?threads=1`),
  }).toEqual({ issue: recorded, threads: recorded });
});

test("the store keeps the eight items read last, newest first", () => {
  for (const at of [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]) {
    recordRecent("alice", { label: `Item ${at}`, path: `/issues/CORE-${at}` });
  }
  expect(readRecents("alice").map((item) => item.label)).toEqual([
    "Item 10",
    "Item 9",
    "Item 8",
    "Item 7",
    "Item 6",
    "Item 5",
    "Item 4",
    "Item 3",
  ]);
});
