import { afterEach, expect, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { issuePageQuery } from "../../api/queries";
import type { Artifact, IssueDetails } from "../../api/types";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { artifact, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { readRecents, useRecordRecents } from "./recents";

/** How many times the hook's host has drawn. The host is the shell, which draws the whole page
 *  under it each time. */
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

/** The shell at `path`, signed in as alice, with `seed` putting the page's reads in the cache. */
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

/** A version of a document, as the document's answer and its issue's document list carry it. */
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

// Every event of an issue reads the issue again, and the answer moves its sequence and its time
// at least; a document's new version moves that document's list of versions too. The shell keeps
// the title alone for the person's recent items, so only a new title draws it again.
test("a new answer of the issue read draws the shell again only when it brings a new title", async () => {
  const issue = issueDetails();
  const key = issuePageQuery(issue.key, "stored_or_live").queryKey;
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

// A project document's read takes a new answer at each of its versions. The shell keeps the
// document's name alone, so only a new name draws it again.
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
