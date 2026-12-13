import { beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../api/client";
import type { Artifact, DispatchEvent, IssueDetails } from "../../api/types";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { ActivityLine } from "./ActivityLine";
import { activityDescription } from "./activity-model";
import type { SentencePart } from "./SentenceParts";

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

// This document is carried by an `artifact.created` frame below as well as read as a route's
// answer, and a frame's payload states the kinds Dispatch writes where the route states a plain
// string. It is written as the literal it is, so both readings take it.
const uploaded = {
  created_at: "2026-09-15T00:00:00Z",
  created_by: { id: "session-1", kind: "session" } as const,
  id: "artifact-2",
  issue_key: "OPS-52",
  kind: "doc" as const,
  name: "cu-update-2026-09-15.md",
  primary: false,
  project: "OPS",
  ref_key: "OPS-52/cu-update-2026-09-15-md",
  session_id: null,
  slug: "cu-update-2026-09-15-md",
  versions: [],
} satisfies Artifact;

const issue: IssueDetails = {
  route_status: null,
  route_holder: null,
  route_status_reason: null,
  holder_state: null,
  last_seen: null,
  takeable_at: null,
  advances: [],
  advances_revision: 0,
  artifacts: [
    {
      created_at: "2026-09-15T00:00:00Z",
      created_by: { id: "alice", kind: "user" },
      id: "artifact-1",
      issue_key: "OPS-52",
      kind: "doc",
      name: "spec.md",
      primary: true,
      project: "OPS",
      ref_key: "OPS-52/spec",
      session_id: null,
      slug: "spec",
      versions: [],
    },
    uploaded,
  ],
  assignee: null,
  claim: null,
  components: { mode: "inherit", ids: [], unknown: [], reason: null, inherited_from: null },
  children: [],
  closed_at: null,
  created_at: "2026-09-15T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  design_gates: [],
  due_date: null,
  external_links: [],
  key: "OPS-52",
  labels: [],
  last_seq: 5,
  number: 52,
  open_asks: [],
  progress: { tasks: null, children: null },
  parent: null,
  blocked_by: [],
  needs: [],
  plan_artifact_id: "",
  decisions_artifact_id: "",
  primary_artifact_id: "artifact-1",
  verification_artifact_id: "",
  priority: null,
  priority_from: null,
  resolved_priority: null,
  project: "OPS",
  rank: "U",
  referenced_by_count: 0,
  route: null,
  repo: null,
  resolved_repo: null,
  status: "todo",
  title: "Customer update",
  updated_at: "2026-09-15T00:00:00Z",
};

const base = {
  actor: { id: "session-1", kind: "session" },
  created_at: "2026-09-15T00:00:00Z",
  issue_key: "OPS-52",
  notify: false,
} as const;

/** Draws `ActivityLine`, with `oneLine` where the row stands for the Activity tab's line. */
function renderLine(
  event: DispatchEvent,
  description: readonly SentencePart[],
  { oneLine = false }: { oneLine?: boolean } = {}
) {
  const getIssue = spyOn(api, "getIssue").mockResolvedValue(issue);
  const listAgents = spyOn(api, "listAgents").mockResolvedValue([]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <MemoryRouter initialEntries={["/issues/OPS-52/conversation"]}>
      <QueryClientProvider client={queryClient}>
        <ActivityLine description={description} event={event} issueKey="OPS-52" oneLine={oneLine} />
      </QueryClientProvider>
    </MemoryRouter>
  );
  return {
    view,
    cleanup: () => {
      view.unmount();
      getIssue.mockRestore();
      listAgents.mockRestore();
    },
  };
}

// The description comes from `activityDescription` itself, so each row holds the model and the
// line to the same contract.
test("an added artifact's name links to the artifact", () => {
  const event: DispatchEvent = {
    ...base,
    id: 4,
    payload: { artifact: uploaded },
    seq: 4,
    type: "artifact.created",
  };
  const { cleanup } = renderLine(event, activityDescription(event));

  try {
    const link = screen.getByRole("link", { name: "cu-update-2026-09-15.md" });
    expect(link.getAttribute("href")).toBe("/issues/OPS-52/artifacts/cu-update-2026-09-15-md");
    expect(screen.getByText(/^added/).textContent).toBe("added cu-update-2026-09-15.md");
  } finally {
    cleanup();
  }
});

// A restore brings the document back under the slug it always had, so its line links the name to
// the document's page, as a creation's does; a delete's line names it with no link.
test("a restored document's line says restored and links its name to the document", () => {
  const restored: DispatchEvent = {
    ...base,
    id: 6,
    payload: { artifact: uploaded },
    seq: 6,
    type: "artifact.restored",
  };
  expect(activityDescription(restored)).toEqual(["restored cu-update-2026-09-15.md"]);
  const { cleanup } = renderLine(restored, ["restored cu-update-2026-09-15.md"]);

  try {
    const link = screen.getByRole("link", { name: "cu-update-2026-09-15.md" });
    expect(link.getAttribute("href")).toBe("/issues/OPS-52/artifacts/cu-update-2026-09-15-md");
    expect(screen.getByText(/^restored/).textContent).toBe("restored cu-update-2026-09-15.md");
  } finally {
    cleanup();
  }
  const removed: DispatchEvent = { ...restored, id: 5, seq: 5, type: "artifact.removed" };
  expect(activityDescription(removed)).toEqual(["removed cu-update-2026-09-15.md"]);
  const deleted = renderLine(removed, ["removed cu-update-2026-09-15.md"]);

  try {
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText(/^removed/).textContent).toBe("removed cu-update-2026-09-15.md");
  } finally {
    deleted.cleanup();
  }

  const removedVersion: DispatchEvent = {
    ...restored,
    id: 7,
    payload: { artifact: uploaded, version: 1 },
    seq: 7,
    type: "artifact.removed",
  };
  expect(activityDescription(removedVersion)).toEqual([
    "removed version 1 of cu-update-2026-09-15.md",
  ]);
  const deletedVersion = renderLine(removedVersion, [
    "removed version 1 of cu-update-2026-09-15.md",
  ]);
  try {
    expect(screen.queryByRole("link")).toBeNull();
    expect(screen.getByText(/^removed version 1/).textContent).toBe(
      "removed version 1 of cu-update-2026-09-15.md"
    );
  } finally {
    deletedVersion.cleanup();
  }
});

test("a saved version's name links to that version once the issue's artifacts are known", async () => {
  const event: DispatchEvent = {
    ...base,
    id: 5,
    payload: {
      artifact_id: "artifact-2",
      name: "cu-update-2026-09-15.md",
      version: {
        authors: [{ id: "session-1", kind: "session" }],
        created_at: "2026-09-15T01:00:00Z",
        named: false,
        number: 2,
        summary: null,
      },
    },
    seq: 5,
    type: "artifact.version",
  };
  const { cleanup } = renderLine(event, activityDescription(event));

  try {
    const link = await screen.findByRole("link", { name: "cu-update-2026-09-15.md" });
    expect(link.getAttribute("href")).toBe("/issues/OPS-52/artifacts/cu-update-2026-09-15-md?v=2");
    expect(screen.getByText(/^saved/).textContent).toBe("saved cu-update-2026-09-15.md v2");
  } finally {
    cleanup();
  }
});

// A correction's line names the document twice - `renamed <old> to <new>` - and the link is
// the last reading of the name in the line's own words, the new title, which is the one that has
// the page: an old title that holds the new one stays words.
test("a renamed artifact's link lands on its new title, not on the old title that holds it", () => {
  const event: DispatchEvent = {
    ...base,
    id: 4,
    payload: { artifact: uploaded, previous_name: "cu-update-2026-09-15.md draft" },
    seq: 4,
    type: "artifact.renamed",
  };
  const { cleanup, view } = renderLine(event, activityDescription(event));
  try {
    const links = screen.getAllByRole("link");
    expect(links).toHaveLength(1);
    expect(links[0]?.textContent).toBe("cu-update-2026-09-15.md");
    expect(links[0]?.getAttribute("href")).toBe("/issues/OPS-52/artifacts/cu-update-2026-09-15-md");
    expect(links[0]?.previousSibling?.textContent).toBe(
      "renamed cu-update-2026-09-15.md draft to "
    );
    expect(view.container.textContent).toBe(
      "renamed cu-update-2026-09-15.md draft to cu-update-2026-09-15.md"
    );
  } finally {
    cleanup();
  }
});

// The quote beside the artifact names it too, and the first occurrence of the name is the quoted
// one. The quote is a text of the record (`ProsePart`), which the link is never looked for in, so
// the link lands on the artifact the line's own words name and the quoted name stays words. The
// line is the Activity tab's, so the quote is the one-line preview.
test("an artifact's link lands on the artifact though the quote beside it names it too", async () => {
  const event: DispatchEvent = {
    ...base,
    id: 4,
    payload: { artifact: uploaded },
    seq: 4,
    type: "artifact.created",
  };
  const { cleanup, view } = renderLine(
    event,
    [
      "replied to “",
      {
        prose: "Does **cu-update-2026-09-15.md** replace the plan?",
        source: undefined,
        tree: undefined,
      },
      "” and added cu-update-2026-09-15.md",
    ],
    { oneLine: true }
  );

  try {
    await waitFor(() => expect(view.container.querySelector("strong")).not.toBeNull());
    const quote = view.container.querySelector("[data-markdown-preview]");
    expect(quote?.textContent).toBe("Does cu-update-2026-09-15.md replace the plan?");
    const links = screen.getAllByRole("link");
    expect(links).toHaveLength(1);
    expect(links[0]?.getAttribute("href")).toBe("/issues/OPS-52/artifacts/cu-update-2026-09-15-md");
    // The one link is in the sentence's own words, never the name the quote repeats before it.
    expect(links[0]?.closest("[data-markdown-preview]")).toBeNull();
    expect(view.container.textContent).toBe(
      "replied to “Does cu-update-2026-09-15.md replace the plan?” and added cu-update-2026-09-15.md"
    );
  } finally {
    cleanup();
  }
});

// The quoted question is a part of its own (`ProsePart`), so the Activity tab's line draws it
// through `MarkdownPreview` at one line: the reader sees bold words, never the `**` their author
// typed.
test("a quoted question is drawn as Markdown rather than as its source", async () => {
  const event = {
    ...base,
    id: 8,
    payload: {
      anchor: null,
      answer: null,
      artifact_id: null,
      asked_of: null,
      asked_of_at: null,
      asked_of_by: null,
      block_id: null,
      author: base.actor,
      created_at: "2026-09-15T00:00:00Z",
      edited_at: null,
      id: "ask-1",
      issue_key: "OPS-52",
      kind: "question",
      multiple: false,
      opened_event_id: 8,
      options: [],
      question: "**Ship** the release tonight?",
      state: "open",
      urgency: "med",
    },
    seq: 8,
    type: "ask.opened",
  } as DispatchEvent;
  const { cleanup, view } = renderLine(event, activityDescription(event), { oneLine: true });

  try {
    await waitFor(() => expect(view.container.querySelector("strong")).not.toBeNull());
    expect(view.container.querySelector("strong")?.textContent).toBe("Ship");
    expect(view.container.textContent).toBe("asked “Ship the release tonight?”");
  } finally {
    cleanup();
  }
});

test("a comment activity keeps its view link", () => {
  const event: DispatchEvent = {
    ...base,
    id: 6,
    payload: {
      anchor: null,
      artifact_name: "spec.md",
      ask_id: null,
      author: { id: "session-1", kind: "session" },
      body: "Looks wrong",
      created_at: "2026-09-15T00:00:00Z",
      edited_at: null,
      id: "comment-1",
      issue_key: "OPS-52",
      reply_to: null,
      resolved: false,
      resolved_at: null,
      resolved_by: null,
      suggestion: null,
    },
    seq: 6,
    type: "comment.created",
  } as DispatchEvent;
  const { cleanup } = renderLine(event, ["commented on spec.md"]);

  try {
    expect(screen.getByText("commented on spec.md")).not.toBeNull();
    expect(screen.getByRole("link", { name: "view" }).getAttribute("href")).toBe(
      "/issues/OPS-52/comments/comment-1"
    );
  } finally {
    cleanup();
  }
});

// A comment's line and its view link are two words: an issue comment's line ends in "commented",
// a word, so with nothing between them a person reads "commentedview", and the same for a
// quoted line ("“Step one.”view").
test("a comment activity's view link reads as a word of its own after the line", () => {
  for (const [description, line] of [
    ["commented", "commented view"],
    ["commented on spec.md: “Step one.”", "commented on spec.md: “Step one.” view"],
  ] as const) {
    const event = {
      ...base,
      id: 8,
      payload: {
        anchor: null,
        artifact_name: "",
        ask_id: null,
        author: { id: "alice", kind: "user" },
        body: "On the issue itself.",
        created_at: "2026-09-15T00:00:00Z",
        edited_at: null,
        id: "comment-2",
        issue_key: "OPS-52",
        reply_to: null,
        resolved: false,
        resolved_at: null,
        resolved_by: null,
        suggestion: null,
      },
      seq: 8,
      type: "comment.created",
    } as DispatchEvent;
    const { cleanup, view } = renderLine(event, [description]);
    try {
      expect(view.container.textContent).toBe(line);
    } finally {
      cleanup();
    }
  }
});

// An agent the line names stays an agent until it is drawn: the claim it took names the
// earlier holder through `AgentName`, a link to that session's live conversation.
test("an agent the line names links to its live conversation", () => {
  const holder = {
    id: "session-one",
    kind: "session" as const,
    origin: { session_title: "Implementer" },
  };
  const event = {
    ...base,
    id: 7,
    payload: {
      claim: { actor: base.actor, at: "2026-09-15T00:00:00Z" },
      key: "OPS-52",
      previous_claim: { actor: holder, at: "2026-09-14T00:00:00Z" },
      reason: "takeover",
      status: "in_progress",
    },
    seq: 7,
    type: "issue.claimed",
  } as DispatchEvent;
  const { cleanup, view } = renderLine(event, ["took the claim from ", { actor: holder }]);

  try {
    expect(view.container.textContent).toBe("took the claim from Implementer");
    expect(screen.getByRole("link", { name: "Implementer" }).getAttribute("href")).toBe(
      "/agents/session-one/live"
    );
  } finally {
    cleanup();
  }
});
