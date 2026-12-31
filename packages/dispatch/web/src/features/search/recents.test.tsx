import { afterEach, expect, spyOn, test } from "bun:test";
import { type QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import type { ReactNode } from "react";
import { MemoryRouter, NavLink } from "react-router-dom";

import { answerRequests } from "../../__tests__/network";
import { api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import { DispatchQueryClient, readOut } from "../../api/query-client";
import type { Artifact, IssueDetails } from "../../api/types";
import { projectArtifactQuery } from "../document/useProjectArtifact";
import { artifactQueryOptions } from "../inbox/PaneDocument";
import { artifact, issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { userPreferenceStorageKey } from "../shell/userPreference";
import { readRecents, useReadableRecents, useRecordRecents } from "./recents";

const shell = { draws: 0 };

function Shell(): ReactNode {
  shell.draws += 1;
  useRecordRecents();
  return null;
}

function RecentRows(): ReactNode {
  return (
    <ul>
      {useReadableRecents("alice").map(({ label, path }) => (
        <li key={path}>{label}</li>
      ))}
    </ul>
  );
}

afterEach(() => {
  shell.draws = 0;
  const storage = window.localStorage;
  for (const login of ["alice", "bob"]) {
    storage.removeItem(userPreferenceStorageKey(login, "search.recents"));
    const prefix = `${userPreferenceStorageKey(login, "search.recent-access")}:`;
    for (let index = storage.length - 1; index >= 0; index -= 1) {
      const key = storage.key(index);
      if (key?.startsWith(prefix)) storage.removeItem(key);
    }
  }
});

function renderShell(
  path: string,
  seed: (queryClient: QueryClient) => void,
  showRecents = false,
  children?: ReactNode
) {
  const queryClient = new DispatchQueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  queryClient.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  seed(queryClient);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={queryClient}>
        <Shell />
        {showRecents && <RecentRows />}
        {children}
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

test("Recent removes a project document refused by ID after reload and keeps a readable sibling", async () => {
  const notes: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab39", "notes"),
    issue_key: null,
    name: "Planning notes",
  };
  const handbook: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab40", "handbook"),
    issue_key: null,
    name: "Team handbook",
  };
  const legacy = { label: "Earlier address-only entry", path: "/projects/CORE/documents/runbook" };
  const handbookPath = "/projects/CORE/documents/handbook";
  const path = "/projects/CORE/documents/notes";
  window.localStorage.setItem(
    userPreferenceStorageKey("alice", "search.recents"),
    JSON.stringify([legacy])
  );
  window.localStorage.setItem(
    userPreferenceStorageKey("bob", "search.recents"),
    JSON.stringify([{ label: "Bob's notes", path, documentId: notes.id }])
  );
  let status = 503;
  answerRequests(
    http.get("/api/v1/projects/CORE/artifacts/notes", () => Response.json(notes)),
    http.get("/api/v1/projects/CORE/artifacts/handbook", () => Response.json(handbook)),
    http.get("/api/v1/artifacts/01a227f1-5121-741a-8008-a46d669bab39", () =>
      Response.json(
        { code: status === 404 ? "ARTIFACT_NOT_FOUND" : "UNAVAILABLE", error: "read failed" },
        { status }
      )
    )
  );
  const sibling = renderShell(handbookPath, () => {});
  try {
    await waitFor(() => expect(readRecents("alice")[0]?.label).toBe("Team handbook"));
  } finally {
    sibling.done();
  }

  const visit = renderShell(path, () => {});
  try {
    await waitFor(() => expect(readRecents("alice")[0]?.label).toBe("Planning notes"));
  } finally {
    visit.done();
  }

  const reload = renderShell("/inbox", () => {}, true);
  try {
    expect(await screen.findByText("Planning notes")).toBeVisible();
    expect(screen.getByText("Team handbook")).toBeVisible();
    expect(screen.getByText("Earlier address-only entry")).toBeVisible();
    expect(reload.queryClient.getQueryData(["artifact-ref", "CORE/notes"])).toBeUndefined();
    await act(async () => {
      await expect(
        reload.queryClient.fetchQuery(artifactQueryOptions(notes.id))
      ).rejects.toMatchObject({
        status: 503,
      });
    });
    expect(screen.getByText("Planning notes")).toBeVisible();

    status = 404;
    await act(async () => {
      await expect(
        reload.queryClient.fetchQuery(artifactQueryOptions(notes.id))
      ).rejects.toMatchObject({
        status: 404,
      });
    });
    expect(screen.queryByText("Planning notes")).toBeNull();
    expect(screen.getByText("Team handbook")).toBeVisible();
    expect(screen.getByText("Earlier address-only entry")).toBeVisible();
    expect(readRecents("alice")).toEqual([
      { documentId: handbook.id, label: "Team handbook", path: handbookPath },
      legacy,
    ]);
    expect(readRecents("bob")[0]?.label).toBe("Bob's notes");
  } finally {
    reload.done();
  }
});

test("a second tab cannot restore a refused document name to shared Recent storage", async () => {
  const notes: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab39", "notes"),
    issue_key: null,
    name: "Private planning notes",
  };
  const handbook: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab40", "handbook"),
    issue_key: null,
    name: "Team handbook",
  };
  const notesPath = "/projects/CORE/documents/notes";
  const handbookPath = "/projects/CORE/documents/handbook";
  const notesQuery = projectArtifactQuery({ kind: "document", project: "CORE", slug: "notes" });
  const storageKey = userPreferenceStorageKey("alice", "search.recents");
  const stored = () => window.localStorage.getItem(storageKey) ?? "";
  let notesUnavailable = false;
  answerRequests(
    http.get("/api/v1/projects/CORE/artifacts/notes", () =>
      notesUnavailable
        ? Response.json({ code: "UNAVAILABLE", error: "read failed" }, { status: 503 })
        : Response.json(notes)
    ),
    http.get("/api/v1/projects/CORE/artifacts/handbook", () => Response.json(handbook)),
    http.get(`/api/v1/artifacts/${notes.id}`, () =>
      Response.json({ code: "ARTIFACT_NOT_FOUND", error: "document not found" }, { status: 404 })
    )
  );

  const refusingTab = renderShell(handbookPath, () => {});
  const otherTab = renderShell(
    notesPath,
    () => {},
    false,
    <>
      <NavLink to="/inbox">Open inbox</NavLink>
      <NavLink to={notesPath}>Open planning document</NavLink>
    </>
  );
  const user = userEvent.setup();
  const open = async (name: string) => {
    const link = screen.getByRole("link", { name });
    await user.click(link);
    expect(link).toHaveAttribute("aria-current", "page");
  };
  const refuseNotes = async () => {
    await act(async () => {
      await expect(
        refusingTab.queryClient.fetchQuery(artifactQueryOptions(notes.id))
      ).rejects.toMatchObject({ status: 404 });
    });
    expect(stored(), "the refusal purged the previously saved document name").not.toContain(
      notes.name
    );
    expect(stored()).toContain(handbook.name);
  };
  try {
    await waitFor(() => {
      expect(stored()).toContain(notes.name);
      expect(stored()).toContain(handbook.name);
    });
    await open("Open inbox");

    notesUnavailable = true;
    await refuseNotes();

    await open("Open planning document");
    const cachedVisit = stored();
    await open("Open inbox");
    await refuseNotes();
    await act(async () => {
      await expect(
        otherTab.queryClient.fetchQuery({ ...notesQuery, staleTime: 0 })
      ).rejects.toMatchObject({ status: 503 });
    });
    await open("Open planning document");
    await act(async () => {
      await readOut(otherTab.queryClient, notesQuery.queryKey)?.catch(() => undefined);
    });
    const visitAfter503 = stored();

    expect(cachedVisit).toContain(handbook.name);
    expect(visitAfter503).toContain(handbook.name);
    expect(
      {
        cachedVisit: cachedVisit.includes(notes.name),
        visitAfter503: visitAfter503.includes(notes.name),
      },
      "the second tab kept the refused document name out of shared Recent storage"
    ).toEqual({ cachedVisit: false, visitAfter503: false });

    await open("Open inbox");
    notesUnavailable = false;
    await act(async () => {
      await expect(
        otherTab.queryClient.fetchQuery({ ...notesQuery, staleTime: 0 })
      ).resolves.toMatchObject({ id: notes.id, name: notes.name });
    });
    await open("Open planning document");
    expect(stored(), "a successful read begun after the refusal restored the name").toContain(
      notes.name
    );
  } finally {
    otherTab.done();
    refusingTab.done();
  }
});

test("Recent hides a legacy document title after a cold by-ID refusal and keeps a verified sibling", async () => {
  const notes: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab39", "notes"),
    issue_key: null,
    name: "Planning notes after access returns",
  };
  const handbook: Artifact = {
    ...artifact("01a227f1-5121-741a-8008-a46d669bab40", "handbook"),
    issue_key: null,
    name: "Team handbook",
  };
  const path = "/projects/CORE/documents/notes";
  const handbookPath = "/projects/CORE/documents/handbook";
  const oldTitle = "Private planning notes";
  const key = userPreferenceStorageKey("alice", "search.recents");
  window.localStorage.setItem(key, JSON.stringify([{ label: oldTitle, path }]));

  let status = 503;
  let addressReads = 0;
  answerRequests(
    http.get("/api/v1/artifacts/01a227f1-5121-741a-8008-a46d669bab39", () =>
      Response.json(
        { code: status === 404 ? "ARTIFACT_NOT_FOUND" : "UNAVAILABLE", error: "read failed" },
        { status }
      )
    ),
    http.get("/api/v1/projects/CORE/artifacts/handbook", () => Response.json(handbook)),
    http.get("/api/v1/projects/CORE/artifacts/notes", () => {
      addressReads += 1;
      return Response.json(notes);
    })
  );

  const sibling = renderShell(handbookPath, () => {});
  try {
    await waitFor(() => expect(readRecents("alice")[0]?.documentId).toBe(handbook.id));
  } finally {
    sibling.done();
  }

  const inbox = renderShell("/inbox", () => {}, true);
  try {
    expect(screen.getByText(oldTitle)).toBeVisible();
    expect(screen.getByText("Team handbook")).toBeVisible();
    expect(inbox.queryClient.getQueryData(["artifact-ref", "CORE/notes"])).toBeUndefined();
    expect(inbox.queryClient.getQueryData(["doc-summary", "CORE", "notes"])).toBeUndefined();
    await act(async () => {
      await expect(
        inbox.queryClient.fetchQuery(artifactQueryOptions(notes.id))
      ).rejects.toMatchObject({ status: 503 });
    });
    expect(screen.getByText(oldTitle)).toBeVisible();
    expect(window.localStorage.getItem(key)).toContain(oldTitle);
    expect(addressReads).toBe(0);

    status = 404;
    await act(async () => {
      await expect(
        inbox.queryClient.fetchQuery(artifactQueryOptions(notes.id))
      ).rejects.toMatchObject({ status: 404 });
    });
    expect(screen.queryByText(oldTitle)).toBeNull();
    expect(screen.getByText("Team handbook")).toBeVisible();
    expect(window.localStorage.getItem(key)).not.toContain(oldTitle);
    expect(readRecents("alice").find((item) => item.path === path)?.label).toBe("Document");
  } finally {
    inbox.done();
  }

  const reload = renderShell("/inbox", () => {}, true);
  try {
    expect(screen.queryByText(oldTitle)).toBeNull();
    expect(screen.getByText("Document")).toBeVisible();
    expect(screen.getByText("Team handbook")).toBeVisible();
    expect(addressReads).toBe(0);
  } finally {
    reload.done();
  }

  const revisit = renderShell(path, () => {});
  try {
    await waitFor(() =>
      expect(readRecents("alice")[0]).toEqual({ documentId: notes.id, label: notes.name, path })
    );
    expect(addressReads).toBe(1);
  } finally {
    revisit.done();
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
