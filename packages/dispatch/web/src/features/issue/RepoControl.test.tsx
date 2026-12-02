import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider, useQuery } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import {
  type Commits,
  type HeldNotifications,
  holdNotifications,
  recordCommits,
} from "../../__tests__/commits";
import { pressAsInputMethod } from "../../__tests__/input-method-keys";
import { keyedAttempt } from "../../__tests__/keyed-attempt";
import { answerIssuePatches } from "../../__tests__/send-answers";
import { ApiError, api } from "../../api/client";
import type { Issue, IssueDetails, IssueSummary, Project } from "../../api/types";
import { NoTooltips } from "../issue-page/NoTooltips";
import { CONTROL_LABELS } from "../issue-page/page-words";
import { draw, settleReads, undraw } from "../issue-page/shared-controls-fixture";
import { RepoControl } from "./RepoControl";

const issue: Issue = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  closed_at: null,
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  due_date: null,
  external_links: [],
  key: "CORE-1",
  labels: [],
  last_seq: 1,
  number: 1,
  parent: null,
  blocked_by: [],
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  project: "CORE",
  rank: "U",
  repo: null,
  resolved_repo: "acme/widgets",
  route: null,
  status: "todo",
  title: "Repository work",
  updated_at: "2026-10-01T00:00:00Z",
};
const summary: IssueSummary = {
  advances: [],
  advances_revision: 0,
  assignee: null,
  blocked_by: [],
  claim: null,
  components: issue.components,
  key: issue.key,
  labels: [],
  last_seq: 1,
  open_asks: 0,
  parent: null,
  primary_artifact_id: "artifact-1",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  progress: { tasks: null, children: null },
  rank: "U",
  repo: null,
  resolved_repo: "acme/widgets",
  due_date: null,
  route: null,
  route_holder: null,
  route_status: null,
  route_status_reason: null,
  status: "todo",
  title: issue.title,
  updated_at: issue.updated_at,
  closed_at: issue.closed_at,
  created_by: issue.created_by,
  created_at: issue.created_at,
};

/** CORE's default repository is acme/widgets, and OTHER's is other/thing. */
const projects: Project[] = [
  {
    created_at: "2026-10-01T00:00:00Z",
    default_repo: "acme/widgets",
    gated_steps: [],
    key: "CORE",
    name: "Core",
    open_asks: 0,
    proven_sessions: false,
  },
  {
    created_at: "2026-10-01T00:00:00Z",
    default_repo: "other/thing",
    gated_steps: [],
    key: "OTHER",
    name: "Other",
    open_asks: 0,
    proven_sessions: false,
  },
];

/** The projects with CORE holding no default repository: a project with none carries no
 *  `default_repo`. */
const noCoreDefault: Project[] = projects.map(({ default_repo, ...project }) =>
  project.key === "CORE" ? project : { ...project, default_repo }
);

const detailKey = ["issue", issue.key] as const;
const listKey = ["issues", "project", issue.project] as const;

/** The control as the issue page draws it: with the repository its host reads from the cache,
 *  each commit of it recorded with that repository. */
function CachedControl({ commits }: { commits: Commits<string | null> }): ReactNode {
  const cached = useQuery<IssueDetails>({
    queryKey: detailKey,
    queryFn: () => Promise.reject(new Error("the test seeds this query")),
    staleTime: Number.POSITIVE_INFINITY,
  });
  if (cached.data === undefined) {
    return null;
  }
  return (
    <commits.Recorded host={cached.data.repo}>
      <RepoControl
        issueKey={cached.data.key}
        project={cached.data.project}
        repo={cached.data.repo}
        resolvedRepo={cached.data.resolved_repo}
      />
    </commits.Recorded>
  );
}

function renderControl(
  own: { repo: string | null; resolvedRepo: string | null },
  listed: Project[] = projects
) {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(listed);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  queryClient.setQueryData<IssueDetails>(detailKey, {
    ...issue,
    repo: own.repo,
    resolved_repo: own.resolvedRepo,
    route_status: null,
    route_holder: null,
    route_status_reason: null,
    holder_state: null,
    last_seen: null,
    takeable_at: null,
    artifacts: [],
    children: [],
    design_gates: [],
    open_asks: [],
    progress: { tasks: null, children: null },
    referenced_by_count: 0,
  });
  queryClient.setQueryData(listKey, [
    { ...summary, repo: own.repo, resolved_repo: own.resolvedRepo },
  ]);
  const user = userEvent.setup();
  // What the box holds, the repository its placeholder names, and its description.
  const commits = recordCommits<string | null>(() => {
    const drawn = box();
    const description = document.getElementById(drawn.getAttribute("aria-describedby") ?? "");
    return `${drawn.value} | ${drawn.placeholder} | ${description?.textContent}`;
  });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <CachedControl commits={commits} />
    </QueryClientProvider>
  );
  return {
    commits,
    user,
    listProjects,
    queryClient,
    unmount: () => {
      view.unmount();
      listProjects.mockRestore();
    },
  };
}

function box(): HTMLInputElement {
  return screen.getByLabelText("Repository of CORE-1") as HTMLInputElement;
}

/** What the box suggests: its `<datalist>`, which no role query reaches. */
function suggestions(): string[] {
  const list = document.getElementById(box().getAttribute("list") ?? "");
  return Array.from(list?.querySelectorAll("option") ?? []).map((option) => option.value);
}

/** Puts `repo` in the box and leaves it, which is what writes it; `""` empties the box. */
async function write(user: UserEvent, repo: string): Promise<void> {
  await user.clear(box());
  if (repo !== "") {
    await user.click(box());
    await user.paste(repo);
  }
  await user.tab();
}

// The suggestion comes from the project list, the read the sidebar and the issue header share:
// the control reads no route of its own.
test("RepoControl suggests the project's default repository, shows the resolved one, and patches repo", async () => {
  // The one read is the project list, which `renderControl` answers at the api client, and the
  // write is answered by `answerIssuePatches`, so a request that reaches the network is one the
  // control should not make.
  const network = spyOn(globalThis, "fetch").mockRejectedValue(
    new Error("RepoControl sent a request")
  );
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/gadgets",
    resolved_repo: "acme/gadgets",
    last_seq: 2,
  });
  const { listProjects, queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  try {
    // The box holds the issue's own repository, which it has none of, so the one it resolves to
    // is its placeholder.
    expect(box().value).toBe("");
    expect(box().placeholder).toBe("acme/widgets");
    // CORE's default alone; OTHER's is absent.
    await waitFor(() => expect(suggestions()).toEqual(["acme/widgets"]));
    expect(listProjects).toHaveBeenCalledTimes(1);
    await write(user, "acme/gadgets");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(box().value).toBe("acme/gadgets");
    expect(queryClient.getQueryData<IssueSummary[]>(listKey)?.[0]?.repo).toBe("acme/gadgets");
    expect(network).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
    network.mockRestore();
  }
});

// Any `owner/name` is a repository the server takes, so the box is not held to the project's
// default: what the reader types is what is written.
test("RepoControl writes an owner/name that is not the project's default", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "zed/elsewhere",
    resolved_repo: "zed/elsewhere",
  });
  const { queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  try {
    await write(user, "zed/elsewhere");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.repo).toBe("zed/elsewhere")
    );
    expect(box().value).toBe("zed/elsewhere");
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl sends null for the clear control", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: null,
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    // The issue's own repository is in the box before the project list has loaded.
    expect(box().value).toBe("acme/gadgets");
    await user.click(screen.getByRole("button", { name: "Clear the repository of CORE-1" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
    // Cleared, the issue inherits again: the box is empty, its placeholder names what it
    // resolves to, and there is nothing left to clear.
    await waitFor(() => expect(box().placeholder).toBe("acme/widgets"));
    expect(box().value).toBe("");
    expect(
      screen.queryByRole("button", { name: "Clear the repository of CORE-1" })
    ).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// An emptied box is the same clearing: there is no repository in a blank box to write.
test("RepoControl sends null for an emptied box", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: null,
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    await write(user, "");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// The box writes what was typed when it is left, so a press on the clear control must not take
// focus from it: the press would write the typed repository, which the reader is throwing away,
// and the click after it would write the clear. One action is one write.
test("RepoControl sends the clear alone when a repository was typed first", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: null,
    resolved_repo: "acme/widgets",
  });
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    await user.clear(box());
    await user.click(box());
    await user.paste("zed/other");
    expect(box().value).toBe("zed/other");
    await user.click(screen.getByRole("button", { name: "Clear the repository of CORE-1" }));
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: null }, keyedAttempt)
    );
    // Cleared, the box is empty and inherits, with what was typed gone from it.
    await waitFor(() => expect(box().placeholder).toBe("acme/widgets"));
    expect(box().value).toBe("");
    expect(patchIssue.mock.calls.map(([, patch]) => patch)).toEqual([{ repo: null }]);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// A browser compiles the box's `pattern` as `^(?:…)$` with the `v` flag, and under that flag a
// bare hyphen in a character class is a syntax error, which makes the browser ignore the
// attribute and log the error. So the attribute is compiled here as a browser compiles it, and
// held to the names the box's own check takes and refuses.
test("RepoControl's pattern compiles as a browser compiles it", () => {
  const { unmount } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    const compiled = new RegExp(`^(?:${box().getAttribute("pattern") ?? ""})$`, "v");
    // Names GitHub holds, which the pattern must take, and names it could hold no repository at,
    // which the pattern must refuse: each list keeps the names the pattern got wrong.
    const held = [
      "acme/widgets",
      "Sjawhar/.knives-ledger",
      "mona-cat_octo/hello--world",
      "artofcode-/x",
    ];
    const notHeld = [
      "acme gadgets",
      "x/..",
      "x/.",
      "-bad/x",
      "own%er/x",
      `owner/${"a".repeat(101)}`,
    ];
    expect(held.filter((name) => !compiled.test(name))).toEqual([]);
    expect(notHeld.filter((name) => compiled.test(name))).toEqual([]);
  } finally {
    unmount();
  }
});

// A typo belongs at the box, not in a 400 a round trip later: the control reads `owner/name`
// itself, writes nothing, and keeps what was typed for the reader to correct.
test("RepoControl refuses a value that is not owner/name without writing it", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await write(user, "acme gadgets");
    expect(await screen.findByRole("alert")).toHaveTextContent(
      "Write the repository as owner/name."
    );
    expect(patchIssue).not.toHaveBeenCalled();
    expect(box().value).toBe("acme gadgets");
    expect(box()).toHaveAttribute("aria-invalid", "true");
    // Corrected, it takes the refusal off and writes.
    patchIssue.mockResolvedValue({ ...issue, repo: "acme/gadgets", resolved_repo: "acme/gadgets" });
    await write(user, "acme/gadgets");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

/** The line `refusal` stands in, and whether it is an item of its own there, apart from the box. */
function lineOf(refusal: HTMLElement) {
  let line = box().parentElement;
  while (line !== null && !line.contains(refusal)) line = line.parentElement;
  if (line === null) throw new Error("expected the box and the refusal on one line");
  const item = (node: Element) => {
    let at: Element = node;
    while (at.parentElement !== line && at.parentElement !== null) at = at.parentElement;
    return at;
  };
  return { line, ownItem: item(refusal) !== item(box()), placeFills: item(box()).classList };
}

// Today's Repository line wraps, so either refusal it draws moves whole onto the next line under
// the box, which fills its line, rather than squeezing it (dispatch://INFRA-5200, c-review F3).
// `e2e/issue.e2e.ts` measures it at 360 px in an open Details.
test("RepoControl's line wraps, and each refusal is an item of its own beside a box that fills the line", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, { code: "INVALID_ISSUE", error: "repo refused by the server" })
  );
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await write(user, "acme gadgets");
    const own = lineOf(await screen.findByRole("alert"));
    expect(own.line.classList.contains("flex-wrap")).toBe(true);
    expect(own.ownItem).toBe(true);
    expect(own.placeFills.contains("w-full")).toBe(true);

    await write(user, "acme/gadgets");
    const server = lineOf(await screen.findByText("repo refused by the server"));
    expect(server.line.classList.contains("flex-wrap")).toBe(true);
    expect(server.ownItem).toBe(true);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// The box holds what is typed to GitHub's own grammar, which is what the server holds it to:
// a name GitHub could hold no repository at reaches the box's refusal rather than a round trip,
// and a name GitHub does hold is written whatever its case, its leading dot or its `.git`.
test("RepoControl refuses a name GitHub could hold no repository at", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    for (const typed of ["x/..", "x/.", "-bad/x", "own%er/x", `owner/${"a".repeat(101)}`]) {
      await write(user, typed);
      expect(await screen.findByRole("alert")).toHaveTextContent(
        "Write the repository as owner/name."
      );
      expect(box().value).toBe(typed);
      expect(box()).toHaveAttribute("aria-invalid", "true");
    }
    expect(patchIssue).not.toHaveBeenCalled();
    patchIssue.mockResolvedValue({
      ...issue,
      repo: "sjawhar/.knives-ledger",
      resolved_repo: "sjawhar/.knives-ledger",
    });
    await write(user, "Sjawhar/.knives-ledger.git");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { repo: "Sjawhar/.knives-ledger.git" },
        keyedAttempt
      )
    );
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    // An owner GitHub serves that its sign-up form would refuse a new account - a doubled
    // hyphen, a hyphen at the end, a managed user's `_<shortcode>` - names a repository the
    // server takes, so the box takes it too.
    patchIssue.mockResolvedValue({
      ...issue,
      repo: "mona-cat_octo/hello--world",
      resolved_repo: "mona-cat_octo/hello--world",
    });
    await write(user, "mona-cat_octo/hello--world");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith(
        "CORE-1",
        { repo: "mona-cat_octo/hello--world" },
        keyedAttempt
      )
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

test("RepoControl restores the issue's repository on Escape", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    await user.click(box());
    await user.paste("-typo");
    expect(box().value).toBe("acme/gadgets-typo");
    await user.keyboard("{Escape}");
    expect(box().value).toBe("acme/gadgets");
    // Escape restored it, so leaving the box writes nothing.
    await user.tab();
    expect(patchIssue).not.toHaveBeenCalled();
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// The Escape that ends an IME composition gives up what the reader was composing, not the
// repository they typed: an Escape that is the input method's, marked `isComposing`, or sent
// unmarked with keyCode 229 after the composition's end, as Safari sends it (WebKit bug 165004),
// restores nothing on `main`'s page. A plain Escape after it restores the issue's repository.
test("RepoControl restores nothing on an input method's Escape, and restores on a plain Escape", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderControl({ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" });
  try {
    await user.click(box());
    await user.paste("-typo");
    pressAsInputMethod(box(), "Escape", {
      beforePlain: () => expect(box().value).toBe("acme/gadgets-typo"),
    });
    expect(box().value).toBe("acme/gadgets");
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// Inside `NoTooltips` the box's place takes Escape (`RepoControl.tsx`), and an input method's
// Escape, marked or sent with keyCode 229 as above, leaves the box open with what was typed in
// it. A plain Escape after it closes the box.
test("inside NoTooltips an input method's Escape leaves the repository box open, and a plain Escape closes it", async () => {
  const user = userEvent.setup();
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const view = draw(
    <RepoControl inRow issueKey="CORE-1" project="CORE" repo={null} resolvedRepo={null} />,
    "inside"
  );
  const scope = within(view.container);
  const field = () => scope.queryByRole("combobox", { name: "Repository of CORE-1" });
  try {
    await user.click(
      scope.getByRole("button", { name: `${CONTROL_LABELS.none}, Repository of CORE-1` })
    );
    const typed = field();
    if (!(typed instanceof HTMLInputElement)) throw new Error("the none control opened no box");
    // The project list's read, which the control starts as it mounts, lands before what follows.
    await settleReads();
    await user.keyboard("acme/web");
    expect(
      pressAsInputMethod(typed, "Escape", {
        beforePlain: () => {
          expect(field()).toBe(typed);
          expect(typed.value).toBe("acme/web");
        },
      })
    ).toEqual({ composing: true, plain: false, safari: true });
    expect(field()).toBeNull();
  } finally {
    undraw(view);
    listProjects.mockRestore();
  }
});

// The placeholder is for sighted readers; the box's description says the same in words, so a
// screen reader hears the target and whether it is the issue's own.
test("RepoControl describes the repository the issue resolves to", async () => {
  const description = () =>
    document.getElementById(box().getAttribute("aria-describedby") ?? "")?.textContent ?? null;
  for (const [own, want] of [
    [
      { repo: null, resolvedRepo: "acme/widgets" },
      "acme/widgets, inherited or the project's default",
    ],
    [{ repo: "acme/gadgets", resolvedRepo: "acme/gadgets" }, "acme/gadgets"],
    [{ repo: null, resolvedRepo: null }, "No repository"],
  ] as const) {
    const { unmount } = renderControl({ ...own });
    try {
      await screen.findByLabelText("Repository of CORE-1");
      expect(description()).toBe(want);
    } finally {
      unmount();
    }
  }
});

// With nothing resolved there is no repository for the placeholder, so it says what the box
// takes, and the description says there is none.
test("RepoControl says No repository when nothing resolves", async () => {
  const { unmount } = renderControl({ repo: null, resolvedRepo: null }, noCoreDefault);
  try {
    // The control is the value of the Repository row of the header's Details, which names it.
    await screen.findByLabelText("Repository of CORE-1");
    expect(screen.queryByText("Repository:")).toBeNull();
    expect(box().placeholder).toBe("owner/name");
    expect(box()).toHaveAccessibleDescription("No repository");
  } finally {
    unmount();
  }
});

// A project with no default repository has nothing to suggest, and its issues take a repository
// all the same, so Details carries the item with an empty suggestion list.
test("RepoControl shows the item for an issue whose project has no default repository", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "zed/elsewhere",
    resolved_repo: "zed/elsewhere",
  });
  const { queryClient, unmount, user } = renderControl(
    { repo: null, resolvedRepo: null },
    noCoreDefault
  );
  try {
    // The project list is read at once; once it is in and React has rendered it, the control has
    // decided.
    await waitFor(() =>
      expect(queryClient.getQueryData<Project[]>(["projects"])).toEqual(noCoreDefault)
    );
    await act(async () => {});
    expect(screen.getByLabelText("Repository of CORE-1")).toBeTruthy();
    expect(suggestions()).toEqual([]);
    await write(user, "zed/elsewhere");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "zed/elsewhere" }, keyedAttempt)
    );
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// What the box lets through, the server decides on: its refusal shows beside the box, and the
// optimistic write is rolled back.
test("RepoControl rolls back and shows the server's refusal", async () => {
  const patchIssue = answerIssuePatches().mockRejectedValue(
    new ApiError(400, {
      code: "INVALID_ISSUE",
      error: 'repo must be "owner/name" (got "acme/gadgets.git/extra")',
    })
  );
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await write(user, "acme/gadgets");
    expect(
      await screen.findByText('repo must be "owner/name" (got "acme/gadgets.git/extra")')
    ).toBeTruthy();
    expect(box().value).toBe("");
    expect(box().placeholder).toBe("acme/widgets");
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// Enter writes what the box holds, and from that press on the control draws it in every commit,
// with the repository the issue then resolves to: the box, its placeholder and its description.
// The pick reaches the issue's cache in a microtask of the press, and the control's host only
// when TanStack Query tells the cache's observers, in a browser a timer later, which the row
// holds back: a commit before that timer that drew the repository the pick replaces is a frame
// of it on screen (INFRA-3904).
test("RepoControl draws the pick, and the repository it resolves to, in every commit from Enter on, while its host still passes the inherited repository it replaces", async () => {
  const save = Promise.withResolvers<Issue>();
  const patchIssue = answerIssuePatches().mockImplementation(() => save.promise);
  const { commits, queryClient, unmount, user } = renderControl({
    repo: null,
    resolvedRepo: "acme/widgets",
  });
  let notifications: HeldNotifications | undefined;
  try {
    await user.click(box());
    await user.paste("acme/gadgets");
    const fromPress = commits.markAt(box(), "keydown");
    notifications = holdNotifications();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    // The cache draws the pick, and its host has not been told.
    expect(queryClient.getQueryData<IssueDetails>(detailKey)?.repo).toBe("acme/gadgets");
    expect(new Set(fromPress().map(({ host }) => host))).toEqual(new Set([null]));
    notifications.tell();
    expect(fromPress().at(-1)?.host).toBe("acme/gadgets");
    await act(async () => {
      save.resolve({ ...issue, repo: "acme/gadgets", resolved_repo: "acme/gadgets", last_seq: 2 });
      await save.promise;
    });
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(fromPress().map(({ drawn }) => drawn)).toEqual(
      fromPress().map(() => "acme/gadgets | acme/gadgets | acme/gadgets")
    );
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

// A reader typing Chinese, Japanese or Korean confirms a word with Enter: that Enter is the input
// method's, marked `isComposing`, or sent unmarked with keyCode 229 after the composition's end, as
// Safari sends it (WebKit bug 165004). It writes nothing; a plain Enter after it writes the box.
test("RepoControl writes nothing on the Enter that confirms an input method's word, and writes on a plain Enter", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/gadgets",
    resolved_repo: "acme/gadgets",
    last_seq: 2,
  });
  const { unmount, user } = renderControl({ repo: null, resolvedRepo: "acme/widgets" });
  try {
    await user.click(box());
    await user.paste("acme/gadgets");
    expect(pressAsInputMethod(box(), "Enter")).toEqual({
      composing: true,
      plain: false,
      safari: true,
    });
    await waitFor(() =>
      expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/gadgets" }, keyedAttempt)
    );
    expect(patchIssue).toHaveBeenCalledTimes(1);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// A pick can land before TanStack Query has told the box's host of it: a background tab holds
// that timer back while a request's answer still lands. Dispatch drops a `.git` suffix before it
// stores a repository (canonicalRepo), so a pick of `acme/widgets.git` on an issue that holds
// `acme/widgets` lands as the repository the host passed at the press, and passes still. The box
// draws what Dispatch stored once the host is told, and keeps no pick Dispatch did not store.
test("RepoControl draws what Dispatch stored once its host is told, when the pick landed first as the repository its host passed at the press", async () => {
  const patchIssue = answerIssuePatches().mockResolvedValue({
    ...issue,
    repo: "acme/widgets",
    resolved_repo: "acme/widgets",
    last_seq: 2,
  });
  const { queryClient, unmount, user } = renderControl({
    repo: "acme/widgets",
    resolvedRepo: "acme/widgets",
  });
  let notifications: HeldNotifications | undefined;
  try {
    await user.clear(box());
    await user.click(box());
    await user.paste("acme/widgets.git");
    notifications = holdNotifications();
    await user.keyboard("{Enter}");
    await waitFor(() =>
      expect(queryClient.getQueryData<IssueDetails>(detailKey)?.last_seq).toBe(2)
    );
    expect(patchIssue).toHaveBeenCalledWith("CORE-1", { repo: "acme/widgets.git" }, keyedAttempt);
    // The pick landed, and its host has been told of nothing.
    expect(notifications.held()).toBeGreaterThan(0);
    notifications.tell();
    expect(box().value).toBe("acme/widgets");
  } finally {
    notifications?.tell();
    unmount();
    patchIssue.mockRestore();
  }
});

/** The control as a row of Details draws it, or on `main`'s page where `inDetails` is false, for
 *  an issue that holds `acme/widgets` of its own, closed or open, with or without the option. */
function renderRow(
  props: { clearWhenClosed?: boolean; disabled: boolean },
  surface: { inDetails: boolean }
) {
  const listProjects = spyOn(api, "listProjects").mockResolvedValue(projects);
  const queryClient = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const control = (
    <RepoControl
      {...props}
      inRow={surface.inDetails}
      issueKey="CORE-1"
      project="CORE"
      repo="acme/widgets"
      resolvedRepo="acme/widgets"
    />
  );
  const view = render(
    <QueryClientProvider client={queryClient}>
      {surface.inDetails ? <NoTooltips>{control}</NoTooltips> : control}
    </QueryClientProvider>
  );
  return {
    unmount: () => {
      view.unmount();
      listProjects.mockRestore();
    },
    user: userEvent.setup(),
  };
}

const CLEAR = "Clear the repository of CORE-1";

// Today's page draws a closed issue's repository as the box and its Clear, both disabled; Details
// draws the value as wrapped text in the box's place, which left the closed issue no Clear at all
// (R7). With the option the Clear stands beside the text, disabled, under its name and with its
// description, and nothing it does can write.
test("in Details, a closed issue with its own repository draws Clear disabled, with its name, beside the wrapped value", async () => {
  const patchIssue = answerIssuePatches();
  const { unmount, user } = renderRow(
    { clearWhenClosed: true, disabled: true },
    { inDetails: true }
  );
  try {
    const value = await screen.findByRole("button", { name: "acme/widgets, Repository of CORE-1" });
    expect(value).toBeDisabled();
    // The value is the wrapped text of the row's place, and not the box.
    expect(value.className).toContain("[overflow-wrap:anywhere]");
    expect(screen.queryByRole("combobox")).toBeNull();

    const clear = screen.getAllByRole("button", { name: CLEAR });
    expect(clear).toHaveLength(1);
    expect(clear[0]).toBeDisabled();
    // Beside the value: the next control in the one place the row draws it in.
    expect(value.nextElementSibling).toBe(clear[0]);
    // The description its `aria-describedby` names is drawn while the text is, and says what a
    // clear would do.
    const describedby = clear[0]?.getAttribute("aria-describedby") ?? "";
    expect(document.getElementById(describedby)).not.toBeNull();
    expect(clear[0]).toHaveAccessibleDescription(
      "Clear it, and the issue inherits a repository again"
    );
    expect(document.querySelectorAll(`[id="${describedby}"]`)).toHaveLength(1);

    // A press of either control writes nothing and opens nothing.
    await user.click(clear[0] as HTMLElement);
    await user.click(value);
    expect(patchIssue).not.toHaveBeenCalled();
    expect(screen.queryByRole("combobox")).toBeNull();
    expect(screen.getAllByRole("button", { name: CLEAR })).toHaveLength(1);
  } finally {
    unmount();
    patchIssue.mockRestore();
  }
});

// The option changes nothing where it is not asked for or cannot apply: Details without it, an
// open issue in Details, and `main`'s page, which draws the box with its Clear whether or not the
// option is passed.
test("without the option, the control draws as before", async () => {
  // Details without the option: the wrapped text, and no Clear beside it.
  const closed = renderRow({ disabled: true }, { inDetails: true });
  try {
    expect(
      await screen.findByRole("button", { name: "acme/widgets, Repository of CORE-1" })
    ).toBeDisabled();
    expect(screen.queryByRole("button", { name: CLEAR })).toBeNull();
  } finally {
    closed.unmount();
  }

  // An open issue in Details, with the option: the text carries no Clear until a press opens the
  // box, which then draws its own one, enabled.
  const open = renderRow({ clearWhenClosed: true, disabled: false }, { inDetails: true });
  try {
    const value = await screen.findByRole("button", { name: "acme/widgets, Repository of CORE-1" });
    expect(screen.queryByRole("button", { name: CLEAR })).toBeNull();
    await open.user.click(value);
    expect(await screen.findByRole("combobox", { name: "Repository of CORE-1" })).toBeEnabled();
    expect(screen.getAllByRole("button", { name: CLEAR })).toHaveLength(1);
    expect(screen.getByRole("button", { name: CLEAR })).toBeEnabled();
  } finally {
    open.unmount();
  }

  // `main`'s page, closed, with the option passed: the box and its one Clear, both disabled.
  const main = renderRow({ clearWhenClosed: true, disabled: true }, { inDetails: false });
  try {
    expect(await screen.findByRole("combobox", { name: "Repository of CORE-1" })).toBeDisabled();
    expect(screen.getAllByRole("button", { name: CLEAR })).toHaveLength(1);
    expect(screen.getByRole("button", { name: CLEAR })).toBeDisabled();
  } finally {
    main.unmount();
  }
});
