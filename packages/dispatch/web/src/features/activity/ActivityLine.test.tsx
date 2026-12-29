import { beforeAll, expect, spyOn, test } from "bun:test";
import {
  IssueClaimEventPayloadSchema,
  IssueReleasedEventPayloadSchema,
  IssueRoleHoldersChangedEventPayloadSchema,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";
import { api } from "../../api/client";
import type { Artifact, DispatchEvent, IssueDetails } from "../../api/types";
import { eventDescription } from "../issue/event-description";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { WHOLE_TEXT } from "../refs/task-comments";
import { ActivityLine } from "./ActivityLine";
import { activityDescription } from "./activity-model";
import type { SentencePart } from "./SentenceParts";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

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
  referenced_by_count: null,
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
        taskComments: WHOLE_TEXT,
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
    expect(links[0]?.closest("[data-markdown-preview]")).toBeNull();
    expect(view.container.textContent).toBe(
      "replied to “Does cu-update-2026-09-15.md replace the plan?” and added cu-update-2026-09-15.md"
    );
  } finally {
    cleanup();
  }
});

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

const sessionEvents = [
  {
    activity: "Unsubscribe requested for an agent",
    description: "Unsubscribe requested for an agent",
    publicActivity: "Unsubscribe requested for session:session-…",
    publicDescription: "Unsubscribe requested for session:session-…",
    payload: { by: base.actor, topics: [] },
    type: "subscription.remove_requested",
  },
  {
    activity: "Unsubscribe requested for an agent",
    description: "Unsubscribe requested for an agent",
    publicActivity: "Unsubscribe requested for session:session-…",
    publicDescription: "Unsubscribe requested for session:session-…",
    payload: { by: base.actor, topics: [] },
    type: "subscription.removed",
  },
  {
    activity: "Unsubscribed an agent",
    description: "Unsubscribed an agent",
    publicActivity: "Unsubscribed session:session-…",
    publicDescription: "Unsubscribed session:session-…",
    payload: { by: base.actor, reported: true, topics: [] },
    type: "subscription.removed",
  },
  {
    activity: "added an agent to an ask's followers",
    description: "an agent follows an ask",
    publicActivity: "added session:session-… to an ask's followers",
    publicDescription: "session:session-… follows an ask",
    payload: { ask_id: "ask-1", by: base.actor },
    type: "ask.follower_added",
  },
  {
    activity: "removed an agent from an ask's followers",
    description: "an agent unfollowed an ask",
    publicActivity: "removed session:session-… from an ask's followers",
    publicDescription: "session:session-… unfollowed an ask",
    payload: { ask_id: "ask-1", by: base.actor },
    type: "ask.follower_removed",
  },
  {
    activity: "added an agent to a thread's followers",
    description: "an agent follows a thread",
    publicActivity: "added session:session-… to a thread's followers",
    publicDescription: "session:session-… follows a thread",
    payload: { by: base.actor, comment_id: "comment-1" },
    type: "thread.follower_added",
  },
  {
    activity: "removed an agent from a thread's followers",
    description: "an agent left a thread",
    publicActivity: "removed session:session-… from a thread's followers",
    publicDescription: "session:session-… left a thread",
    payload: { by: base.actor, comment_id: "comment-1" },
    type: "thread.follower_removed",
  },
] as const;

test.each([...sessionEvents])(
  "$type, $description: renders missing and empty sessions without links and keeps its public session reference",
  (kind) => {
    for (const sessionId of [undefined, "", "session-visible"]) {
      const payload =
        sessionId === undefined ? kind.payload : { ...kind.payload, session_id: sessionId };
      const event = { ...base, id: 8, payload, seq: 8, type: kind.type } as DispatchEvent;
      for (const [description, expected] of [
        [activityDescription(event), sessionId ? kind.publicActivity : kind.activity],
        [eventDescription(event), sessionId ? kind.publicDescription : kind.description],
      ] as const) {
        const line = renderLine(event, description);
        try {
          expect(line.view.container.textContent).toBe(expected);
          if (sessionId) {
            expect(screen.getByRole("link").getAttribute("href")).toBe(
              "/agents/session-visible/live"
            );
          } else {
            expect(screen.queryByRole("link")).toBeNull();
          }
        } finally {
          line.cleanup();
        }
      }
    }
  }
);

const hiddenClaim = {
  actor: { id: "dispatch", kind: "system" },
  at: "2026-09-14T00:00:00Z",
} as const;
const publicClaim = {
  actor: {
    id: "session-visible",
    kind: "session",
    origin: { session_title: "Implementer" },
  },
  at: hiddenClaim.at,
} as const;
const claimPayload = {
  key: "OPS-52",
  status: "in_progress",
  repo: null,
  resolved_repo: null,
  claim: null,
} as const;

const sessionClaimEvents = [
  {
    name: "a takeover from a hidden session",
    activity: "took the claim from dispatch",
    description: "Claim taken from dispatch",
    event: {
      ...base,
      id: 10,
      seq: 10,
      type: "issue.claimed",
      payload: IssueClaimEventPayloadSchema.parse({
        ...claimPayload,
        claim: { actor: base.actor, at: base.created_at },
        previous_claim: hiddenClaim,
        reason: "takeover",
      }),
    },
    link: null,
  },
  {
    name: "a takeover with everything public",
    activity: "took the claim from Implementer",
    description: "Claim taken from Implementer",
    event: {
      ...base,
      id: 10,
      seq: 10,
      type: "issue.claimed",
      payload: IssueClaimEventPayloadSchema.parse({
        ...claimPayload,
        claim: { actor: base.actor, at: base.created_at },
        previous_claim: publicClaim,
        reason: "takeover",
      }),
    },
    link: "/agents/session-visible/live",
  },
  {
    name: "a person's release of a hidden session's claim",
    activity: "released dispatch's claim",
    description: "Claim released",
    event: {
      ...base,
      actor: { id: "alice", kind: "user" },
      id: 11,
      seq: 11,
      type: "issue.released",
      payload: IssueReleasedEventPayloadSchema.parse({
        ...claimPayload,
        previous_claim: hiddenClaim,
        reason: "released",
      }),
    },
    link: null,
  },
  {
    name: "a person's release with everything public",
    activity: "released Implementer's claim",
    description: "Claim released",
    event: {
      ...base,
      actor: { id: "alice", kind: "user" },
      id: 11,
      seq: 11,
      type: "issue.released",
      payload: IssueReleasedEventPayloadSchema.parse({
        ...claimPayload,
        previous_claim: publicClaim,
        reason: "released",
      }),
    },
    link: "/agents/session-visible/live",
  },
  ...[
    { name: "a hidden session", claim: hiddenClaim },
    { name: "a public session", claim: publicClaim },
  ].flatMap(({ name, claim }) => [
    {
      name: `${name} releasing its own claim`,
      activity: "released the claim",
      description: "Claim released",
      event: {
        ...base,
        actor: claim.actor,
        id: 12,
        seq: 12,
        type: "issue.released" as const,
        payload: IssueReleasedEventPayloadSchema.parse({
          ...claimPayload,
          previous_claim: claim,
          reason: "released",
        }),
      },
      link: null,
    },
    {
      name: `${name}'s claim released on close`,
      activity: "released the claim with the close",
      description: "Claim released on close",
      event: {
        ...base,
        id: 13,
        seq: 13,
        type: "issue.released" as const,
        payload: IssueReleasedEventPayloadSchema.parse({
          ...claimPayload,
          status: "done",
          previous_claim: claim,
          reason: "closed",
        }),
      },
      link: null,
    },
  ]),
] satisfies readonly {
  name: string;
  activity: string;
  description: string;
  event: DispatchEvent;
  link: string | null;
}[];

test.each(sessionClaimEvents)("$name renders in both event views", (kind) => {
  for (const [description, expected, link] of [
    [activityDescription(kind.event), kind.activity, kind.link],
    [
      eventDescription(kind.event),
      kind.description,
      kind.event.type === "issue.claimed" ? kind.link : null,
    ],
  ] as const) {
    const line = renderLine(kind.event, description);
    try {
      expect(line.view.container.textContent).toBe(expected);
      if (link === null) {
        expect(screen.queryByRole("link")).toBeNull();
      } else {
        expect(screen.getByRole("link", { name: "Implementer" }).getAttribute("href")).toBe(link);
      }
    } finally {
      line.cleanup();
    }
  }
});

test.each([
  {
    name: "no role holders left in the canonical outsider form",
    holders: [],
    previous_holders: [],
    activity: "cleared the role holders",
    description: "Role holders cleared",
  },
  {
    name: "a visible role holder beside removed hidden holders",
    holders: [{ role: "reviewer", session: "session-visible", recorded_at: base.created_at }],
    previous_holders: [
      { role: "architect", session: "session-earlier", recorded_at: hiddenClaim.at },
    ],
    activity: "gave the roles to reviewer session-visible",
    description: "Roles given: reviewer session-visible",
  },
  {
    name: "role holders with everything public",
    holders: [
      { role: "reviewer", session: "session-visible", recorded_at: base.created_at },
      { role: "implementer", session: "session-private", recorded_at: base.created_at },
    ],
    previous_holders: [
      { role: "architect", session: "session-earlier", recorded_at: hiddenClaim.at },
    ],
    activity: "gave the roles to reviewer session-visible, implementer session-private",
    description: "Roles given: reviewer session-visible, implementer session-private",
  },
])("$name renders in both event views", (kind) => {
  const event: DispatchEvent = {
    ...base,
    id: 14,
    seq: 14,
    type: "issue.role_holders_changed",
    payload: IssueRoleHoldersChangedEventPayloadSchema.parse({
      key: "OPS-52",
      holders: kind.holders,
      previous_holders: kind.previous_holders,
    }),
  };
  for (const [description, expected] of [
    [activityDescription(event), kind.activity],
    [eventDescription(event), kind.description],
  ] as const) {
    const line = renderLine(event, description);
    try {
      expect(line.view.container.textContent).toBe(expected);
      expect(screen.queryByRole("link")).toBeNull();
    } finally {
      line.cleanup();
    }
  }
});

test.each([
  {
    name: "a hidden controller that comes, for an outsider",
    session: "",
    previous_session: null,
    activity: "registered a controller",
    description: "Controller registered",
  },
  {
    name: "a hidden controller that goes, for an outsider",
    session: null,
    previous_session: "",
    activity: "cleared the controller",
    description: "Controller cleared",
  },
  {
    name: "a controller that comes, for a member",
    session: "session-private",
    previous_session: null,
    activity: "registered a controller",
    description: "Controller registered",
  },
  {
    name: "a controller that goes, for a member",
    session: null,
    previous_session: "session-private",
    activity: "cleared the controller",
    description: "Controller cleared",
  },
])("$name reads true in both event views", (change) => {
  const event: DispatchEvent = {
    ...base,
    id: 15,
    seq: 15,
    type: "project.controller_changed",
    payload: {
      session: change.session,
      previous_session: change.previous_session,
      written_at: base.created_at,
    },
  };
  expect(activityDescription(event)).toBe(change.activity);
  expect(eventDescription(event)).toBe(change.description);
});
