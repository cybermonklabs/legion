import { beforeAll, expect, jest, spyOn, test } from "bun:test";
import { WrittenIssueEventPayloadSchema } from "@legion/contracts";
import { turn, turnsUntil } from "@legion/test-fixtures/fake-clock";
import { focusManager, notifyManager, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, within } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { liveSocketFor } from "../api/live-socket";
import { oneTaskNotifications } from "../api/notify-scheduler";
import { MIN_REFETCH_INTERVAL_MS } from "../api/query-refresh";
import type {
  AgentStateRow,
  ArchitectureSource,
  Artifact,
  DispatchEvent,
  IssueChild,
  IssueDetails,
  IssueReferenceSummary,
  Message,
  MessageRead,
  Project,
  UserIssueState,
} from "../api/types";
import { App } from "../app";
import { CREDENTIAL_POLL_INTERVAL_MS } from "../features/credentials/pending";
import { AGENT_REGISTRY_POLL_MS } from "../features/refs/agent-registry";
import { warmMarkdownRenderer } from "../features/refs/markdown-engine";
import { appQueryClient, inABrowser } from "./app-query-client";
import { commentThreadPage } from "./comment-fixture";
import { realClock, settle } from "./fake-clock";
import { graphNode } from "./graph-fixture";
import { installIntersectionObserver } from "./intersection-observer";
import { answerIssuePageReads } from "./issue-page-reads";
import { details } from "./issue-picks";
import { installFakeLiveSockets } from "./live-socket-harness";
import { architectureTree, issueCollaborators } from "./search-fixture";
import { userOnFakeClock } from "./user";
// Warm the lazy route modules before installing the test clock.
import "../features/issue-page/IssuePage";
import "../features/project/ProjectPage";
import "../features/margin/Margin";

// The eight Chromium rows of e2e/refetch-budget.e2e.ts named in e2e/row-moves.ts.
// The fixture is the other session and the network, not the reader: the routes, poll timers,
// event subscription, batching, planner, query client and rendered components are the app's.
const now = "2026-09-09T00:00:00Z";
const bob = { id: "bob", kind: "session" } as const;
const alice = { id: "alice", kind: "user" } as const;
const planner = "019a1c01-0d7b-7a2a-8e93-4a5b6c7d8e01";
const neverHeld = "00000000-0000-4000-8000-000000000002";
const ended = ["00000000-0000-4000-8000-000000000003", "00000000-0000-4000-8000-000000000004"];
const pollPaths = ["/api/v1/credential-requests", "/api/v1/agents/states"] as const;
const pollDelays = [CREDENTIAL_POLL_INTERVAL_MS, AGENT_REGISTRY_POLL_MS];
// Event payloads carry the stored issue, not fields added by the detail endpoint.
const issueWritePayload = WrittenIssueEventPayloadSchema.unwrap().strip();
const pad = (index: number) => String(index + 1).padStart(2, "0");
const detailOf = (key: string) => `/api/v1/issues/${key}`;
const summaryOf = (key: string) => `${detailOf(key)}/summary`;
const citationsOf = (issues: readonly IssueDetails[]) =>
  issues.map(({ key }) => `dispatch://${key}`);
const plannerLink = `[Planner](dispatch://agent/${planner})`;

beforeAll(async () => {
  await warmMarkdownRenderer();
});

function issue(
  project: string,
  number: number,
  title: string,
  fields: Partial<IssueDetails> = {}
): IssueDetails {
  const key = `${project}-${number}`;
  const spec: Artifact = {
    created_at: now,
    created_by: alice,
    id: `spec-${key}`,
    issue_key: key,
    kind: "doc",
    name: "spec.md",
    primary: true,
    project,
    ref_key: `${key}/spec`,
    session_id: null,
    slug: "spec",
    versions: [],
  };
  return {
    ...details,
    artifacts: [spec],
    assignee: null,
    key,
    number,
    primary_artifact_id: spec.id,
    priority: null,
    project,
    status: "triage",
    title,
    ...fields,
  };
}

function project(key: string, name: string): Project {
  return { created_at: now, gated_steps: [], key, name, open_asks: 0, proven_sessions: false };
}

function message(key: string, body: string, number: number) {
  return {
    author: bob,
    body,
    broadcast_id: null,
    created_at: now,
    deleted_at: null,
    deleted_by: null,
    deliveries: [],
    edited_at: null,
    id: `00000000-0000-4000-8000-${String(number).padStart(12, "0")}`,
    in_reply_to: null,
    issue_key: key,
    reply_block: null,
    target: null,
  } satisfies Message;
}

function navigation() {
  const nav = screen.queryByRole("navigation", { name: "Navigation" });
  return nav === null ? null : within(nav);
}
const turns = () => within(screen.getByRole("list", { name: "Conversation turns" }));
const header = () => within(screen.getByTestId("issue-header")).getByRole("heading", { level: 1 });

async function advance(ms: number): Promise<void> {
  await act(async () => {
    if (ms > 0) jest.advanceTimersByTime(ms);
    await settle();
    await turn();
  });
}

// turnsUntil awaits `turn`, but `each` is synchronous. Putting an async act in `each` would
// overlap it with the next act and strand React's pending renders.
const clockTurn = { turn: () => advance(1) };

async function advanceTo(at: number): Promise<void> {
  // Let the promises and React updates for each batch run before later timers fire. The deadline
  // remains absolute: rendering and the test's own checks cannot extend it by a tick.
  while (Date.now() < at) await advance(Math.min(25, at - Date.now()));
}

async function visibleBy(find: () => HTMLElement | null, maximum: number, label: string) {
  const deadline = Date.now() + maximum;
  while (find() === null && Date.now() < deadline) {
    await advance(Math.min(25, deadline - Date.now()));
  }
  const element = find();
  expect(element, `${label} within ${maximum} ms`).not.toBeNull();
  expect(element).toBeVisible();
  if (element === null) throw new Error(label);
  return element;
}

type Read = { url: URL; timed: boolean };
const pathOf = ({ url }: Read) => `${url.pathname}${url.search}`;
function readCounts(reads: readonly string[]): string {
  const counts = new Map<string, number>();
  for (const read of reads) {
    const path = read.split("?")[0] ?? read;
    counts.set(path, (counts.get(path) ?? 0) + 1);
  }
  return [...counts]
    .sort((a, b) => b[1] - a[1])
    .slice(0, 12)
    .map(([path, count]) => `${count} × ${path}`)
    .join("\n");
}

const pinnedRead = (url: URL) =>
  url.pathname === "/api/v1/issues" && url.searchParams.get("pinned") === "true";
const projectRead = (url: URL) =>
  url.pathname === "/api/v2/projects/CORE/issues" && Number(url.searchParams.get("limit")) > 1;
const sidebarReads = {
  pinned: pinnedRead,
  projects: (url: URL) => url.pathname === "/api/v1/projects",
  waitingCount: (url: URL) => url.pathname === "/api/v1/me/asks/waiting-count",
};

function fixture(seed: {
  issues: IssueDetails[];
  projects: Project[];
  messages?: Message[];
  waiting?: number;
  tagPolls?: boolean;
  spec?: { artifact: Artifact; markdown: string };
}) {
  const issues = new Map(seed.issues.map((item) => [item.key, item]));
  const messages = [...(seed.messages ?? [])];
  const state: Record<string, UserIssueState> = {};
  const projects = seed.projects;
  const reads: Read[] = [];
  const unsupported: string[] = [];
  const inFlight = new Set<Read>();
  const events: DispatchEvent[] = [];
  let lastSettled = Date.now();
  let wrappedPolls = 0;
  let poll = false;
  let windowStart = 0;
  let held: ((url: URL) => boolean) | undefined;
  const release = Promise.withResolvers<void>();
  const heldReads: Read[] = [];
  const aborted: string[] = [];
  const sent = (match: (url: URL) => boolean, from = 0) =>
    reads.slice(from).filter(({ url }) => match(url));
  const current = (key: string) => {
    const item = issues.get(key);
    if (item === undefined) throw new Error(`no response issue for ${key}`);
    return item;
  };
  const response = (url: URL, method: string): Response | undefined => {
    const path = url.pathname;
    const json = (value: unknown) => Response.json(value);
    const page = (items: unknown[]) => json({ items, limit: 100, offset: 0, total: items.length });
    if (method === "GET") {
      if (path === "/auth/whoami") return json({ ...alice, event_head: "0", login: "alice" });
      if (path === "/api/v1/projects") return json(projects);
      if (path === "/api/v2/projects/CORE/issues") {
        const status = url.searchParams.get("status");
        const matches = [...issues.values()].filter(
          (item) => item.project === "CORE" && (status === null || item.status === status)
        );
        const limit = Number(url.searchParams.get("limit") ?? 50);
        const offset = Number(url.searchParams.get("offset") ?? 0);
        return json({
          items: matches.slice(offset, offset + limit),
          limit,
          offset,
          total: matches.length,
        });
      }
      if (path === "/api/v1/issues") {
        const items = [...issues.values()];
        const project = url.searchParams.get("project");
        const openOnly = url.searchParams.get("open") === "true";
        return json(
          pinnedRead(url)
            ? items.filter(({ key }) => state[key]?.pinned)
            : items.filter(
                (item) => item.project === project && (!openOnly || item.closed_at === null)
              )
        );
      }
      if (path === "/api/v1/me/state") return json(state);
      if (path === "/api/v1/me/asks/waiting-count") return json({ count: seed.waiting ?? 0 });
      if (path === pollPaths[0])
        return url.searchParams.has("approver")
          ? json({ pending: [] })
          : Response.json({ error: "approver is required" }, { status: 400 });
      if (path === pollPaths[1]) {
        if (!url.searchParams.has("id") && !url.searchParams.has("role")) {
          return Response.json({ error: "an id or role is required" }, { status: 400 });
        }
        const items = url.searchParams.getAll("id").includes(planner)
          ? [
              {
                capabilities: ["aside", "btw"],
                dir: "/srv/planner",
                host: "box-1",
                last_seen: null,
                machine_id: "box-1",
                roles: ["planner"],
                session_id: planner,
                state: "live",
                title: "Planner",
              } satisfies AgentStateRow,
            ]
          : [];
        return page(items);
      }
      if (path === "/api/v1/agents/known") {
        return json({
          sessions: url.searchParams
            .getAll("id")
            .filter((id) => ended.includes(id))
            .map((id) => ({ session_id: id, title: null })),
        });
      }
      if (path === "/api/v1/projects/CORE/architecture") {
        return json(
          architectureTree(
            seed.spec === undefined
              ? {}
              : {
                  components: [
                    {
                      depends_on: [],
                      done: 0,
                      external: false,
                      id: "web",
                      issues: [],
                      own_done: 0,
                      own_total: 0,
                      parent: null,
                      paths: [],
                      prose: "The **SPA**.\n",
                      source: "legion/reference-arch",
                      title: "Web",
                      total: 0,
                    },
                  ],
                }
          )
        );
      }
      if (path === "/api/v1/projects/CORE/architecture-sources" && seed.spec !== undefined) {
        return json([
          {
            branch: "main",
            components: 1,
            created_at: now,
            created_by: alice,
            enabled: true,
            last_commit: "0000000000000000000000000000000000000001",
            last_error: null,
            last_sync_at: now,
            project: "CORE",
            repo: "legion/reference-arch",
          } satisfies ArchitectureSource,
        ]);
      }
      if (/^\/api\/v1\/projects\/[^/]+\/architecture-sources$/.test(path)) return json([]);
      if (seed.spec !== undefined && path === `/api/v1/artifacts/${seed.spec.artifact.id}/text`) {
        return json({
          markdown: seed.spec.markdown,
          token: "sha256:budget",
          version: 1,
          unsettled: false,
        });
      }
      if (path === "/api/v1/references") {
        const to = url.searchParams.get("to") ?? "";
        return json({
          edges: [],
          node: graphNode({ id: to, kind: "block", text: "The budget anchor sits here." }),
        });
      }
      const read = /^\/api\/v1\/issues\/([^/]+)(?:\/(.*))?$/.exec(path);
      if (read?.[1] !== undefined) {
        const item = current(read[1]);
        switch (read[2]) {
          case undefined:
            return json(item);
          case "summary": {
            const summary: IssueReferenceSummary = {
              documents: (item.artifacts ?? []).map(({ id, kind, name, primary, slug }) => ({
                id,
                kind,
                name,
                primary,
                slug,
                latest_version: 1,
              })),
              key: item.key,
              project: item.project,
              status: item.status,
              title: item.title,
            };
            return json(summary);
          }
          case "messages":
            return json(
              messages
                .filter(({ issue_key }) => issue_key === item.key)
                .map((message) => ({ message, replies: [] }) satisfies MessageRead)
            );
          case "comments":
            return url.searchParams.has("order") ? json(commentThreadPage([])) : json([]);
          case "events": {
            const after = Number(url.searchParams.get("after") ?? 0);
            const matching = events.filter(
              (event) => event.issue_key === item.key && event.seq > after
            );
            if (url.searchParams.get("order") === "desc") matching.reverse();
            return json(matching.slice(0, Number(url.searchParams.get("limit") ?? 100)));
          }
          case "asks":
          case "handoffs":
          case "subscribers":
            return json([]);
          case "collaborators":
            return json(issueCollaborators({ issue_key: item.key }));
          case "map":
            return json({
              arrows: [],
              lanes: (item.children ?? []).map((child) => ({
                cards: [
                  {
                    ...child,
                    column: 0,
                    priority: null,
                    priority_from: null,
                    resolved_priority: null,
                  },
                ],
                head: null,
              })),
              outside: [],
            });
        }
      }
    }
    // The suite's existing transport answers unrelated shell reads, e.g. the empty replies and
    // priority counts. Unknown routes are still errors there, not empty successes here.
    return undefined;
  };

  return {
    reads,
    heldReads,
    aborted,
    current,
    messages,
    state,
    issues,
    unsupported,
    events,
    sent,
    release: release.resolve,
    hold: (match: (url: URL) => boolean) => {
      held = match;
    },
    reset: () => {
      windowStart = reads.length;
    },
    get pollCount() {
      return wrappedPolls;
    },
    get gets() {
      return reads
        .slice(windowStart)
        .filter(
          ({ url, timed }) =>
            url.pathname.startsWith("/api/") &&
            !(seed.tagPolls && timed && pollPaths.some((path) => path === url.pathname))
        )
        .map(pathOf);
    },
    async quiet() {
      const deadline = Date.now() + 30_000;
      while (inFlight.size > 0 || Date.now() - lastSettled < 500) {
        if (Date.now() >= deadline)
          throw new Error(`traffic did not settle: ${[...inFlight].map(pathOf).join(", ")}`);
        await advance(25);
      }
    },
    install() {
      const fetchOf = globalThis.fetch;
      const intervalOf = globalThis.setInterval;
      const interval = spyOn(globalThis, "setInterval").mockImplementation(((
        callback: (...args: unknown[]) => void,
        ms?: number,
        ...args: unknown[]
      ) => {
        if (typeof callback !== "function" || !pollDelays.includes(ms ?? 0))
          return intervalOf(callback, ms, ...args);
        wrappedPolls++;
        return intervalOf(
          (...params: unknown[]) => {
            poll = true;
            try {
              callback(...params);
            } finally {
              poll = false;
            }
          },
          ms,
          ...args
        );
      }) as typeof setInterval);
      const fetch = spyOn(globalThis, "fetch").mockImplementation((async (input, init) => {
        const url = new URL(
          input instanceof Request ? input.url : String(input),
          window.location.origin
        );
        const method = init?.method ?? (input instanceof Request ? input.method : "GET");
        const read = { timed: poll, url };
        if (method === "GET") reads.push(read);
        inFlight.add(read);
        try {
          let answer: Response | undefined;
          try {
            answer = response(url, method);
          } catch (error) {
            unsupported.push(`${method} ${pathOf(read)}: ${String(error)}`);
            throw error;
          }
          if (answer === undefined) return await fetchOf(input, init);
          if (
            method === "GET" &&
            held?.(url) &&
            sent((other) => other.pathname === url.pathname).length === 1
          ) {
            heldReads.push(read);
            const signal = init?.signal ?? (input instanceof Request ? input.signal : undefined);
            const onAbort = () => {
              aborted.push(pathOf(read));
            };
            signal?.addEventListener("abort", onAbort, { once: true });
            try {
              await release.promise;
            } finally {
              signal?.removeEventListener("abort", onAbort);
            }
            if (signal?.aborted) throw signal.reason;
          }
          return answer;
        } finally {
          inFlight.delete(read);
          lastSettled = Date.now();
        }
      }) as typeof globalThis.fetch);
      return () => {
        fetch.mockRestore();
        interval.mockRestore();
        expect(unsupported).toEqual([]);
      };
    },
  };
}

type Fixture = ReturnType<typeof fixture>;

interface Feed {
  writeIssue: (
    item: IssueDetails,
    changes: Partial<IssueDetails>,
    changed: string[]
  ) => Promise<void>;
  event: (
    event:
      | Omit<
          Extract<DispatchEvent, { type: "user_state.updated" }>,
          "id" | "seq" | "created_at" | "notify"
        >
      | Omit<
          Extract<DispatchEvent, { type: "message.created" }>,
          "id" | "seq" | "created_at" | "notify"
        >
  ) => Promise<void>;
}

async function withPage(
  at: string,
  data: Fixture,
  body: (page: Feed) => Promise<void>
): Promise<void> {
  await inABrowser(async () => {
    jest.useFakeTimers();
    const client = appQueryClient();
    const sockets = installFakeLiveSockets();
    answerIssuePageReads((id) =>
      [...data.issues.values()]
        .flatMap((item) => item.artifacts ?? [])
        .find((artifact) => artifact.id === id)
    );
    const originalPath = window.location.href;
    window.history.replaceState(null, "", at);
    const restore = data.install();
    const originalMatchMedia = window.matchMedia;
    window.matchMedia = ((media: string) => ({
      ...originalMatchMedia.call(window, media),
      matches: false,
      addEventListener() {},
      removeEventListener() {},
    })) as typeof window.matchMedia;
    focusManager.setFocused(true);
    notifyManager.setScheduler(oneTaskNotifications());
    let view: ReturnType<typeof render> | undefined;
    try {
      view = render(
        <MemoryRouter initialEntries={[at]}>
          <QueryClientProvider client={client}>
            <App />
          </QueryClientProvider>
        </MemoryRouter>
      );
      await turnsUntil(
        "the signed-in app starts its live socket",
        () => {
          expect(data.unsupported, "fixture responses while signing in").toEqual([]);
          return sockets.sockets.length > 0;
        },
        { ...clockTurn, state: () => data.reads.map(pathOf).join("\n") }
      );
      const socket = sockets.latest();
      act(() => socket.open());
      const { sub } = socket.subscribed("events");
      act(() => socket.receive({ type: "events_start", sub, since: "0", replay_complete: true }));
      let seq = 0;
      const deliver = async (
        make: (meta: {
          id: number;
          seq: number;
          created_at: string;
          notify: boolean;
        }) => DispatchEvent
      ) => {
        seq++;
        const event = make({ id: seq, seq, created_at: now, notify: false });
        data.events.push(event);
        await act(async () => {
          socket.receive({ event, id: String(event.id), sub, type: "event" });
          await settle();
        });
      };
      await body({
        event: (draft) => deliver((meta) => ({ ...meta, ...draft })),
        writeIssue: (item, changes, changed) => {
          const next = { ...data.current(item.key), ...changes, last_seq: seq + 1 };
          data.issues.set(item.key, next);
          return deliver((meta) => {
            const frame = {
              ...meta,
              actor: bob,
              issue_key: item.key,
              project: item.project,
              payload: issueWritePayload.parse({
                ...next,
                ancestors: next.parent === null ? [] : [next.parent],
                changed,
                ...(changed.includes("status") ? { thread_logins: [] } : {}),
              }),
            };
            return changes.status === "done"
              ? { ...frame, type: "issue.closed" }
              : { ...frame, type: "issue.updated" };
          });
        },
      });
    } finally {
      data.release();
      view?.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      focusManager.setFocused(undefined);
      notifyManager.setScheduler((callback) => callback());
      window.matchMedia = originalMatchMedia;
      window.history.replaceState(null, "", originalPath);
      realClock();
      restore();
    }
  });
}

async function drain(data: Fixture): Promise<void> {
  await advanceTo(Date.now() + MIN_REFETCH_INTERVAL_MS);
  await data.quiet();
}

async function barrier(data: Fixture, source: IssueDetails, page: Feed): Promise<string> {
  await visibleBy(
    () => screen.queryByRole("heading", { level: 1, name: source.title }),
    2_000,
    source.title
  );
  const loads = data.sent((url) => url.pathname === detailOf(source.key)).length;
  expect(loads, `the page read ${source.key} before the barrier`).toBeGreaterThan(0);
  const title = `${source.title} (barrier 1)`;
  await page.writeIssue(source, { title }, ["title"]);
  await visibleBy(() => screen.queryByRole("heading", { level: 1, name: title }), 20_000, title);
  expect(header()).toHaveTextContent(title);
  expect(data.sent((url) => url.pathname === detailOf(source.key)).length).toBeGreaterThan(loads);
  return title;
}

function summaryReads(reads: readonly string[], issues: readonly IssueDetails[]): string[] {
  const expected = new Set(issues.map(({ key }) => summaryOf(key)));
  return reads.filter((path) => expected.has(path)).sort();
}

test("budget: 20 title writes to issues the page does not show send at most 5 reads, and a change the page shows lands within 2 s", async () => {
  const references = Array.from({ length: 50 }, (_, i) =>
    issue("CORE", i + 1, `Budget reference ${pad(i)}`)
  );
  const unshown = Array.from({ length: 20 }, (_, i) =>
    issue(
      i % 2 === 0 ? "CORE" : "OTHER",
      (i % 2 === 0 ? 51 : 1) + Math.floor(i / 2),
      `Unshown issue ${pad(i)}`
    )
  );
  const document: Artifact = {
    created_at: now,
    created_by: alice,
    id: "artifact-budget-spec",
    issue_key: "CORE-61",
    kind: "doc",
    name: "spec.md",
    primary: true,
    project: "CORE",
    ref_key: "CORE-61/spec",
    session_id: null,
    slug: "spec",
    versions: [],
  };
  const child = issue("CORE", 62, "Budget child", { parent: "CORE-61", status: "todo" });
  const childRowFixture: IssueChild = {
    active_at: now,
    blockers: [],
    external_links: [],
    key: child.key,
    status: child.status,
    subtree_done: 0,
    subtree_total: 0,
    title: child.title,
  };
  const source = issue("CORE", 61, "Budget source", {
    artifacts: [document],
    children: [childRowFixture],
    primary_artifact_id: document.id,
  });
  const extras = [
    plannerLink,
    ...ended.map((id) => `dispatch://agent/${id}`),
    `dispatch://agent/${neverHeld}`,
    "dispatch://CORE/component/web",
    `dispatch://${source.key}/spec#b-809fcd5c-93ba-4246-b9dc-799ff6dabe34`,
  ];
  const data = fixture({
    issues: [source, child, ...references, ...unshown],
    projects: [project("CORE", "Core"), project("OTHER", "Other")],
    spec: {
      artifact: document,
      markdown: ["The budget anchor sits here.", ...citationsOf(references)].join("\n\n"),
    },
    messages: [message(source.key, [...citationsOf(references), ...extras].join("\n"), 10)],
  });
  await withPage(`/issues/${source.key}/conversation`, data, async (page) => {
    const names = /^CORE-\d+, Triage, Budget reference \d\d$/;
    await turnsUntil(
      "the 50 named summary links",
      () => screen.queryAllByRole("link", { name: names }).length === 50,
      { ...clockTurn, state: () => data.reads.map(pathOf).join("\n") }
    );
    expect(turns().getAllByRole("link", { name: names })).toHaveLength(50);
    const list = screen.getByRole("list", { name: "Conversation turns" });
    expect(list.querySelectorAll('a[data-dispatch-ref] svg[data-status-glyph="○"]')).toHaveLength(
      50
    );
    expect(list).not.toHaveTextContent("Budget reference");
    for (const id of ended)
      expect(turns().queryAllByRole("link", { name: `dispatch://agent/${id}` })).toHaveLength(1);
    // An unlisted session stays a link until the batched known-session read answers.
    await turnsUntil(
      "the never-held session resolves to text",
      () => turns().queryByRole("link", { name: `dispatch://agent/${neverHeld}` }) === null,
      { ...clockTurn, state: () => data.reads.map(pathOf).join("\n") }
    );
    expect(turns().queryAllByRole("link", { name: `dispatch://agent/${neverHeld}` })).toHaveLength(
      0
    );
    await barrier(data, source, page);
    await drain(data);
    const knownReads = data.sent((url) => url.pathname === "/api/v1/agents/known");
    expect(knownReads, "batched session reads at the mount").toHaveLength(1);
    expect(knownReads.flatMap(({ url }) => url.searchParams.getAll("id")).sort()).toEqual(
      [neverHeld, ...ended].sort()
    );
    data.reset();

    const written = new Set<string>();
    const start = Date.now();
    for (const [index, item] of unshown.entries()) {
      await advanceTo(start + index * 150);
      await page.writeIssue(item, { title: `${item.title} renamed` }, ["title"]);
      written.add(item.key);
    }
    await drain(data);
    const reads = data.gets;
    const untouched = reads.filter((get) => {
      const key = /^\/api\/v1\/issues\/([^/?]+)(\/summary)?(\?|$)/.exec(get)?.[1];
      return key !== undefined && !written.has(decodeURIComponent(key));
    });
    expect(reads.length, `GETs in the window, by path:\n${readCounts(reads)}`).toBeLessThanOrEqual(
      5
    );
    expect(untouched, "reads of an issue no write touched").toEqual([]);

    const [first] = references;
    if (first === undefined) throw new Error("no cited issue");
    const renamed = `${first.title} renamed`;
    await page.writeIssue(first, { title: renamed }, ["title"]);
    await visibleBy(
      () => turns().queryByRole("link", { name: `${first.key}, Triage, ${renamed}` }),
      2_000,
      "renamed citation"
    );
    await userOnFakeClock().click(screen.getByRole("tab", { name: "Children" }));
    const childRow = () =>
      within(screen.getByRole("tabpanel"))
        .getAllByRole("listitem")
        .find((li) => li.textContent?.includes(`${child.key} · ${child.title}`));
    expect(childRow()).toHaveTextContent("Todo");
    const changedChild = { ...child, status: "in_progress" } satisfies IssueDetails;
    data.issues.set(source.key, {
      ...data.current(source.key),
      children: [{ ...childRowFixture, status: changedChild.status }],
    });
    await page.writeIssue(child, { status: changedChild.status }, ["status"]);
    await visibleBy(
      () => {
        const row = childRow();
        return row?.textContent?.includes("In progress") ? row : null;
      },
      2_000,
      "In progress child"
    );
  });
});

function citingPage() {
  const targets = Array.from({ length: 50 }, (_, i) =>
    issue("CORE", i + 1, `Cited issue ${pad(i)}`)
  );
  const source = issue("CORE", 51, "Citing source");
  const lines = ["The issues this one waits on:", ...citationsOf(targets)];
  const data = fixture({
    issues: [source, ...targets],
    projects: [project("CORE", "Core")],
    messages: [message(source.key, lines.join("\n"), 10)],
    tagPolls: true,
  });
  return { data, source, targets };
}

async function fiftyCitations(names: RegExp): Promise<void> {
  await turnsUntil(
    "the 50 cited links",
    () => screen.queryAllByRole("link", { name: names }).length === 50,
    { ...clockTurn, state: () => screen.getByRole("main").textContent?.slice(0, 400) ?? "" }
  );
  expect(turns().getAllByRole("link", { name: names })).toHaveLength(50);
}

test("first load: a page citing 50 issues sends as many reads as it did before the status mark, one summary of each issue", async () => {
  const { data, source, targets } = citingPage();
  await withPage(`/issues/${source.key}/conversation`, data, async () => {
    await fiftyCitations(/^CORE-\d+(, Triage,)? Cited issue \d\d$/);
    await data.quiet();
    expect(data.pollCount, "poll intervals the timed-poll tag wrapped").toBeGreaterThan(0);
    const firstLoad = data.gets;
    expect(summaryReads(firstLoad, targets), "summary reads of the cited issues").toEqual(
      targets.map(({ key }) => summaryOf(key)).sort()
    );
    // The sg2 base sends exactly 70. The header change adds four independently named once-only
    // paths and expects exactly 74 on the combined tree, not a range or a higher ceiling.
    expect(firstLoad.length, `GETs at the first load, by path:\n${readCounts(firstLoad)}`).toBe(70);
  });
});

async function statusWrites(setOff?: (typeof pollPaths)[number]): Promise<void> {
  const { data, source, targets } = citingPage();
  const [cited] = targets;
  if (cited === undefined) throw new Error("no cited issue");
  const uncited = issue("CORE", 52, "Uncited issue");
  data.issues.set(uncited.key, uncited);
  await withPage(`/issues/${source.key}/conversation`, data, async (page) => {
    await fiftyCitations(/^CORE-\d+, Triage, Cited issue \d\d$/);
    await barrier(data, source, page);
    await drain(data);
    expect(data.pollCount, "poll intervals the timed-poll tag wrapped").toBeGreaterThan(0);
    if (setOff !== undefined) {
      // Let the real query's own interval cross the fetch boundary, and show that the counter
      // leaves it out. A later write-triggered fetch of the same path must still count.
      data.reset();
      const before = data.reads.length;
      await advanceTo(Date.now() + 2 * Math.max(...pollDelays));
      expect(
        data.sent((url) => url.pathname === setOff, before).some(({ timed }) => timed),
        `actual interval GET ${setOff}`
      ).toBe(true);
      expect(
        data.gets.filter((get) => get.split("?")[0] === setOff),
        `true timer poll excluded: ${setOff}`
      ).toEqual([]);
    }
    const named = (words: string, title: string) =>
      turns().queryByRole("link", { name: `${cited.key}, ${words}, ${title}` });
    const windowOf = async (write: () => Promise<void>) => {
      data.reset();
      await write();
      await drain(data);
      return data.gets;
    };
    const issueReads = (gets: readonly string[]) =>
      gets.filter((get) => get.startsWith("/api/v1/issues/"));
    const renaming = await windowOf(async () => {
      const title = `${cited.title} renamed`;
      await page.writeIssue(cited, { title }, ["title"]);
      await visibleBy(() => named("Triage", title), 5_000, "renamed citation");
    });
    for (const { before, glyph, status, words } of [
      { before: "Triage", glyph: "◐", status: "in_progress", words: "In progress" },
      { before: "In progress", glyph: "✓", status: "done", words: "Done" },
    ] as const) {
      const title = `${cited.title} renamed before ${status}`;
      const changed = status === "done" ? ["status", "closed_at"] : ["status"];
      const fields = { status, ...(status === "done" ? { closed_at: now } : {}) };
      const owed = await windowOf(async () => {
        await page.writeIssue(uncited, fields, changed);
        await page.writeIssue(cited, { title }, ["title"]);
        await visibleBy(
          () => named(before, title),
          5_000,
          `rename beside uncited move to ${status}`
        );
      });
      const moving = await windowOf(async () => {
        await page.writeIssue(cited, fields, changed);
        const ref = await visibleBy(() => named(words, title), 5_000, `cited move to ${status}`);
        expect(ref.querySelector("svg[data-status-glyph]")).toHaveAttribute(
          "data-status-glyph",
          glyph
        );
        if (setOff !== undefined) await fetch(setOff);
      });
      expect(
        moving.length,
        `GETs after the move to ${status}, by path:\n${readCounts(moving)}\nafter a rename beside the uncited issue's move:\n${readCounts(owed)}`
      ).toBeLessThanOrEqual(owed.length);
      expect(issueReads(moving), `issue reads after the move to ${status}`).toEqual(
        issueReads(renaming)
      );
    }

    const fresh = issue("CORE", 53, "Newly cited issue");
    data.issues.set(fresh.key, fresh);
    const posted = message(source.key, `Next, dispatch://${fresh.key} goes out.`, 11);
    data.messages.push(posted);
    await page.event({
      actor: bob,
      issue_key: source.key,
      project: source.project,
      type: "message.created",
      payload: { ...posted, thread_logins: [] },
    });
    await visibleBy(
      () => turns().queryByRole("link", { name: `${fresh.key}, Triage, ${fresh.title}` }),
      5_000,
      "new citation"
    );
    await drain(data);
    expect(summaryReads(data.gets, [fresh]), "summary reads of the newly cited issue").toEqual([
      summaryOf(fresh.key),
    ]);
  });
}

test("status writes: moving and closing a cited issue each send no more reads than renaming it, and a newly cited issue's summary is read once", async () => {
  await statusWrites();
});

for (const path of pollPaths) {
  test(`status writes' control: a read of ${path} that a move sets off counts against the move, and the row fails`, async () => {
    const failure = await statusWrites(path).then(
      () => undefined,
      (error: unknown) => error
    );
    expect(failure, "the status writes row fails").toBeInstanceOf(Error);
    const [moved = ""] = (failure instanceof Error ? failure.message : String(failure)).split(
      "\nafter a rename"
    );
    expect(moved).toContain("GETs after the move to in_progress, by path:");
    expect(moved).toMatch(new RegExp(`^1 × ${path}$`, "m"));
  });
}

test("sidebar: an issue event while the sidebar's first reads are in flight discards none of them", async () => {
  const subject = issue("OTHER", 1, "Sidebar subject");
  const elsewhere = issue("CORE", 1, "Waiting elsewhere");
  const data = fixture({
    issues: [subject, elsewhere],
    projects: [project("CORE", "Core"), project("OTHER", "Other")],
    waiting: 1,
  });
  data.hold((url) => Object.values(sidebarReads).some((reads) => reads(url)));
  await withPage(`/issues/${subject.key}`, data, async (page) => {
    await turnsUntil("the first three sidebar reads are held", () => data.heldReads.length === 3, {
      ...clockTurn,
      state: () => data.heldReads.map(pathOf).join("\n"),
    });
    await barrier(data, subject, page);
    data.release();
    const inbox = await visibleBy(
      () => navigation()?.queryByRole("link", { name: /^Inbox\s*1$/ }) ?? null,
      2_000,
      "the held count"
    );
    expect(inbox).toHaveTextContent(/^Inbox\s*1$/);
    for (const key of ["CORE", "OTHER"])
      expect(
        screen
          .getByRole("navigation", { name: "Navigation" })
          .querySelector(`a[href="/projects/${key}"]`)
      ).toBeVisible();
    await drain(data);
    const sent = {
      pinned: data.sent(sidebarReads.pinned).length,
      projects: data.sent(sidebarReads.projects).length,
      waitingCount: data.sent(sidebarReads.waitingCount).length,
    };
    expect(sent).toEqual({ pinned: 1, projects: 1, waitingCount: 1 });
    expect(data.aborted, "discarded initial sidebar reads").toEqual([]);
  });
});

test("pin: a pin from another tab shows in this tab's sidebar within 2 s with one pinned-list read", async () => {
  const item = issue("CORE", 1, "Pinned elsewhere");
  const data = fixture({ issues: [item], projects: [project("CORE", "Core")] });
  await withPage(`/issues/${item.key}`, data, async (page) => {
    const nav = () => screen.queryByRole("navigation", { name: "Navigation" });
    await visibleBy(
      () => nav()?.querySelector('a[href="/projects/CORE"]') ?? null,
      2_000,
      "Core project link"
    );
    const title = await barrier(data, item, page);
    await drain(data);
    expect(nav()?.querySelector(`a[href="/issues/${item.key}"]`)).toBeNull();
    const before = data.reads.length;
    const state = { dismissed: [], last_read_seq: 0, pinned: true, seq: 2 };
    data.state[item.key] = state;
    await page.event({
      actor: alice,
      issue_key: null,
      project: item.project,
      type: "user_state.updated",
      payload: { changed: ["pinned"], login: "alice", state },
    });
    const pin = await visibleBy(
      () => navigation()?.queryByRole("link", { name: `${item.key} ${title}` }) ?? null,
      2_000,
      "pinned issue link"
    );
    expect(pin).toHaveTextContent(title);
    await drain(data);
    expect(data.sent(pinnedRead, before)).toHaveLength(1);
  });
});

test("project board: 20 title writes 250 ms apart send at most 7 list reads and the last title shows within 2 s", async () => {
  const issues = Array.from({ length: 20 }, (_, i) => issue("CORE", i + 1, `Board card ${pad(i)}`));
  const first = issues[0];
  const last = issues.at(-1);
  if (first === undefined || last === undefined) throw new Error("no issues seeded");
  const data = fixture({ issues, projects: [project("CORE", "Core")] });
  const viewport = installIntersectionObserver((node) => {
    const status = node.getAttribute("data-board-column");
    return status === null ? undefined : { visible: status === "triage" ? 100 : 0 };
  });
  try {
    await withPage("/projects/CORE", data, async (page) => {
      const card = (item: IssueDetails, title = item.title) => {
        const board = screen.queryByRole("region", { name: "Project board" });
        return board === null
          ? null
          : within(board).queryByRole("article", { name: `${item.key} ${title}` });
      };
      const button = await visibleBy(
        () => screen.queryByRole("button", { name: "Board" }),
        2_000,
        "Board view control"
      );
      await userOnFakeClock().click(button);
      await visibleBy(() => card(last), 2_000, "last card before the burst");
      expect(screen.queryByRole("table", { name: "Project issues table" })).toBeNull();
      const barrierTitle = `${first.title} (barrier 1)`;
      await page.writeIssue(first, { title: barrierTitle }, ["title"]);
      await visibleBy(() => card(first, barrierTitle), 2_000, "first card's event barrier");
      await drain(data);
      const before = data.reads.length;
      const start = Date.now();
      for (const [index, item] of issues.entries()) {
        await advanceTo(start + index * 250);
        await page.writeIssue(item, { title: `${item.title} renamed` }, ["title"]);
      }
      await visibleBy(() => card(last, `${last.title} renamed`), 2_000, "last renamed card");
      await drain(data);
      const listReads = data.sent(projectRead, before);
      expect(listReads.length, "CORE project list GETs").toBeGreaterThan(0);
      expect(listReads.length, "CORE project list GETs").toBeLessThanOrEqual(7);
    });
  } finally {
    viewport.restore();
  }
});
