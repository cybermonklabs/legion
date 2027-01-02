import { afterEach, beforeAll, beforeEach, expect, jest, type Mock, spyOn, test } from "bun:test";
import { IDEMPOTENCY_KEY_TTL_MS } from "@legion/contracts/dispatch-api-constants";
import { QueryClient, QueryClientProvider, QueryObserver } from "@tanstack/react-query";
import { act, type RenderResult, render, screen, waitFor, within } from "@testing-library/react";
import userEvent, { type UserEvent } from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, Route, Routes } from "react-router-dom";

import { fakeDocumentRuntime } from "../../__tests__/document-runtime";
import { jump, realClock, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { ALICE_DETAILS_KEY, openIssueDetails } from "../../__tests__/issue-details";
import { reloadKeepingWrites } from "../../__tests__/kept-sends-harness";
import { installRefusingCloses } from "../../__tests__/refusing-closes-storage";
import { statesOf } from "../../__tests__/registry-states";
import { signedInClient } from "../../__tests__/reloaded-write";
import { stopTheLateWrite } from "../../__tests__/stop-late-write";
import { userOnFakeClock } from "../../__tests__/user";
import { api } from "../../api/client";
import { eventRefreshTargets } from "../../api/event-refresh";
import { refreshQueries } from "../../api/query-refresh";
import type { Artifact, DispatchEvent, IssueDetails, Subscriber } from "../../api/types";
import { newSendKey } from "../../lib/send-key";
import { activityDescription } from "../activity/activity-model";
import { DocumentRuntime } from "../doc/runtime";
import { DocumentPage } from "../document/DocumentPage";
import { renderRecipients } from "../inbox/ask-recipients-fixture";
import { emulateChromiumFocusFixup } from "../issue-page/chromium-focus-fixup";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { DetailsPeople } from "../issue-page/details-more";
import { NoTooltips } from "../issue-page/NoTooltips";
import { MarginProvider } from "../margin/margin-context";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { MAX_BACKOFF_MS, SEND_DEADLINE_MS } from "../writes/keyed-write";
import { PendingWritesIndicator } from "../writes/PendingWritesIndicator";
import { replayLedgerIdle } from "../writes/replay-ledger";
import { KEPT_SEND_RESUME_MS, type KeptState } from "../writes/write-storage";
import { isLive, writesOf } from "../writes/write-store";
import { EARLIER_TRY_KEPT_TEXT } from "../writes/write-words";
import { eventDescription } from "./event-description";
import { idlePriorityWrite, mockHeaderReads } from "./header-fixture";
import { IssueHeader } from "./IssueHeader";
import { stateForIssue } from "./pins";

const AGENT = "0123456789abcdef";

const PLANNER: Subscriber = {
  last_seen: 1,
  live: true,
  removable: true,
  session_id: AGENT,
  title: "Planner",
  topics: [],
};

const TESTER: Subscriber = { ...PLANNER, session_id: "fedcba9876543210", title: "Tester" };

const NOTE =
  "Unsubscribe requested. No released agent program can confirm this yet, so it stays here even after the agent has stopped listening. If messages from here still reach the agent, tell it to unsubscribe. If the agent never comes back, you need do nothing.";

const WHAT_A_REQUEST_DOES =
  "The agent's program ends the subscription when it gets your request, and tells the agent. A request also ends a subscription the agent makes later, however much later. You cannot take a request back.";

const NOT_TAKEN = "Could not request the unsubscribe.";

const SAME_KEY =
  "Retry sends it again. If you retry within 24 hours of the first try, Dispatch keeps it only once. After 24 hours, a Retry is a new write, and it can be saved twice.";

const NEW_REQUEST = "A Retry makes a new request, which also ends a subscription made since.";

const PERHAPS_NEW = "A Retry can make a new request, which also ends a subscription made since.";

const LOST = "Your unsubscribe request may have been saved.";

const ISSUE: IssueDetails = { ...issueDetails(), artifacts: [] };

const DOCUMENT: Artifact = {
  created_at: "2026-09-10T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-1",
  issue_key: null,
  kind: "doc",
  name: "Design notes",
  primary: false,
  project: "CORE",
  ref_key: "CORE/design-notes",
  session_id: null,
  slug: "design-notes",
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-09-10T00:00:00Z",
      named: false,
      number: 1,
      summary: null,
    },
  ],
};

let listed: Subscriber[] = [PLANNER];

interface Sent {
  readonly keepalive: boolean | undefined;
  readonly key: string | null;
  readonly path: string;
}

let sent: Sent[] = [];
let answer: () => Promise<Response> = () => Promise.reject(new Error("no answer was given"));
let mocks: Pick<Mock<() => unknown>, "mockRestore">[] = [];

const taken = async (): Promise<Response> => new Response(null, { status: 202 });
const lost = (): Promise<Response> => Promise.reject(new TypeError("Failed to fetch"));
const refusedBeforeKey = (code: string, status: number) => async (): Promise<Response> =>
  Response.json({ code, error: "refused" }, { status });
const refusedWith = (code: string, status: number) => async (): Promise<Response> =>
  Response.json(
    { code, error: "refused" },
    { headers: { "Idempotency-Key": sent.at(-1)?.key ?? "" }, status }
  );

beforeAll(async () => {
  await warmMarkdownRenderer();
});

beforeEach(() => {
  listed = [PLANNER];
  sent = [];
  const network = globalThis.fetch;
  const answered = (input: string | URL | Request, init?: RequestInit): Promise<Response> => {
    if (init?.method !== "DELETE") return network(input, init);
    sent.push({
      keepalive: init.keepalive,
      key: new Headers(init.headers).get("Idempotency-Key"),
      path: String(input),
    });
    return answer();
  };
  mocks = [
    spyOn(globalThis, "fetch").mockImplementation(answered as typeof fetch),
    spyOn(api, "listAgentStates").mockImplementation(statesOf([])),
    spyOn(api, "listAgents").mockResolvedValue([]),
  ];
});

afterEach(() => {
  for (const mock of mocks) mock.mockRestore();
  window.localStorage.removeItem(ALICE_DETAILS_KEY);
});

interface OpenPlace {
  readonly client: QueryClient;
  readonly close: () => void;
  readonly container: HTMLElement;
}

function pageClient(): QueryClient {
  const client = new QueryClient({
    defaultOptions: {
      mutations: { retry: false },
      queries: { retry: false, staleTime: Number.POSITIVE_INFINITY },
    },
  });
  client.setQueryData(["whoami"], { event_head: "0", kind: "user", login: "alice" });
  return client;
}

function drawn(client: QueryClient, ui: ReactNode, at = "/issues/CORE-1") {
  return render(
    <MemoryRouter initialEntries={[at]}>
      <QueryClientProvider client={client}>
        <main>
          <MarginProvider>{ui}</MarginProvider>
        </main>
      </QueryClientProvider>
    </MemoryRouter>
  );
}

async function openHeader(): Promise<OpenPlace> {
  const client = pageClient();
  const restoreReads = mockHeaderReads();
  const subscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => listed);
  const view = drawn(
    client,
    <IssueHeader
      documentArtifact={undefined}
      isClosed={false}
      issue={ISSUE}
      priorityWrite={idlePriorityWrite}
      state={stateForIssue(undefined, ISSUE.key)}
    />
  );
  const user = userEvent.setup();
  await openIssueDetails(user);
  await user.click(await screen.findByRole("button", { name: `Subscribers: ${listed.length}` }));
  return {
    client,
    close: () => {
      view.unmount();
      subscribers.mockRestore();
      restoreReads();
    },
    container: view.container,
  };
}

async function openDetails(): Promise<OpenPlace> {
  const client = pageClient();
  const subscribers = spyOn(api, "getIssueSubscribers").mockImplementation(async () => listed);
  const view = drawn(
    client,
    <NoTooltips>
      <DetailsPeople issue={ISSUE} state={undefined} />
    </NoTooltips>
  );
  await userEvent.click(await screen.findByRole("button", { name: /^Subscribers: ?[1-9]/u }));
  return {
    client,
    close: () => {
      view.unmount();
      subscribers.mockRestore();
    },
    container: view.container,
  };
}

async function openDocument(): Promise<OpenPlace> {
  const client = pageClient();
  const reads = [
    spyOn(api, "getProjectArtifact").mockResolvedValue(DOCUMENT),
    spyOn(api, "getArtifact").mockResolvedValue(DOCUMENT),
    spyOn(api, "getArtifactText").mockResolvedValue({
      markdown: "# Design notes",
      token: "sha256:design-notes",
      unsettled: false,
      version: 1,
    }),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
    spyOn(api, "listArtifactAsks").mockResolvedValue([]),
    spyOn(api, "getReferences").mockResolvedValue({
      edges: [],
      node: graphNode({ id: DOCUMENT.id, kind: "artifact" }),
    }),
    spyOn(api, "getArtifactSubscribers").mockImplementation(async () => listed),
  ];
  const { connections, runtime, sync } = fakeDocumentRuntime({ text: "# Design notes" });
  const view = drawn(
    client,
    <DocumentRuntime.Provider value={runtime}>
      <Routes>
        <Route element={<DocumentPage />} path="/projects/:key/documents/:slug" />
      </Routes>
    </DocumentRuntime.Provider>,
    "/projects/CORE/documents/design-notes"
  );
  await screen.findByTestId("artifact-header");
  await waitFor(() => expect(connections).toHaveLength(1));
  sync();
  await screen.findByRole("region", { name: "Subscribed agents" });
  return {
    client,
    close: () => {
      view.unmount();
      for (const read of reads) read.mockRestore();
    },
    container: view.container,
  };
}

async function openQuestion(owner: {
  readonly artifact_id: string | null;
  readonly issue_key: string | null;
}): Promise<OpenPlace> {
  const page = await renderRecipients({
    client: pageClient(),
    props: { followers: [], owner },
    subscribers: listed,
  });
  page.getIssueSubscribers.mockImplementation(async () => listed);
  page.getArtifactSubscribers.mockImplementation(async () => listed);
  return { client: page.queryClient, close: page.unmount, container: document.body };
}

interface ListPlace {
  readonly from: string;
  readonly name: string;
  readonly open: () => Promise<OpenPlace>;
  readonly owner: Pick<DispatchEvent, "artifact_id" | "issue_key">;
  readonly path: string;
  readonly saved: string;
}

const ON_ISSUE = {
  from: "CORE-1",
  owner: { artifact_id: null, issue_key: "CORE-1" },
  path: `/api/v2/issues/CORE-1/subscribers/${AGENT}`,
  saved: "CORE-1",
} as const;

const ON_DOCUMENT = {
  owner: { artifact_id: DOCUMENT.id, issue_key: null },
  path: `/api/v2/artifacts/${DOCUMENT.id}/subscribers/${AGENT}`,
} as const;

const LISTS: ListPlace[] = [
  {
    ...ON_ISSUE,
    name: "the issue page's header",
    open: openHeader,
  },
  {
    ...ON_ISSUE,
    name: "the issue page's Details",
    open: openDetails,
  },
  {
    ...ON_DOCUMENT,
    from: "CORE/design-notes",
    name: "a project document",
    open: openDocument,
    saved: "Design notes",
  },
  {
    ...ON_ISSUE,
    name: "a question on an issue",
    open: () => openQuestion(ON_ISSUE.owner),
  },
  {
    ...ON_DOCUMENT,
    from: "this document",
    name: "a question on a document",
    open: () => openQuestion(ON_DOCUMENT.owner),
    saved: "this document",
  },
];

test.each(LISTS)(
  "$name draws an agent that its reader may not see by its id, with no title and no time",
  async ({ open }) => {
    listed = [{ ...PLANNER, last_seen: 0, live: false, title: "" }];
    const place = await open();
    try {
      const row = place.container.querySelector<HTMLElement>(
        `[data-details-property="subscriber:${AGENT}"]`
      );
      expect(row?.querySelector("time")).toBeNull();
      expect(row?.querySelector(`[href*="${AGENT}"]`)).not.toBeNull();
      expect(within(row as HTMLElement).getByRole("button", { name: "Unsubscribe" })).toBeEnabled();
    } finally {
      place.close();
    }
  }
);

const LINES = [
  {
    line: activityDescription,
    name: "the activity and the history",
  },
  {
    line: eventDescription,
    name: "a pinned event and an event's body",
  },
];

function subscriptionEvent(
  type: "subscription.remove_requested" | "subscription.removed",
  payload: Record<string, unknown> = {},
  owner: ListPlace["owner"] = ON_ISSUE.owner
): DispatchEvent {
  return {
    ...owner,
    actor: { id: "alice", kind: "user" },
    created_at: "2026-09-24T07:00:00Z",
    id: 10,
    notify: true,
    payload: { by: { id: "alice", kind: "user" }, session_id: AGENT, topics: [], ...payload },
    project: "CORE",
    seq: 10,
    type,
  } as DispatchEvent;
}

test.each(LINES)("$name say unsubscribed for the program's report alone", ({ line }) => {
  const agent = { sessionId: AGENT, storedTitle: undefined };
  const requested = ["Unsubscribe requested for ", agent];
  expect({
    halfDone: line(subscriptionEvent("subscription.remove_requested", { pending: true })),
    olderBuild: line(subscriptionEvent("subscription.removed", { request_event_id: 9 })),
    notReported: line(
      subscriptionEvent("subscription.removed", { reported: false, request_event_id: 9 })
    ),
    reported: line(
      subscriptionEvent("subscription.removed", { reported: true, request_event_id: 9 })
    ),
    request: line(subscriptionEvent("subscription.remove_requested")),
  }).toEqual({
    halfDone: requested,
    notReported: requested,
    olderBuild: requested,
    reported: ["Unsubscribed ", agent],
    request: requested,
  });
});

async function confirmUnsubscribe(page: OpenPlace, user: UserEvent): Promise<void> {
  const place = within(page.container);
  await user.click(place.getByRole("button", { name: "Unsubscribe" }));
  await user.click(
    within(place.getByRole("dialog", { name: "Unsubscribe" })).getByRole("button", {
      name: "Confirm",
    })
  );
}

function buttonIn({ container }: OpenPlace, title: string): HTMLElement {
  const row = within(container).getByText(title).closest("li");
  if (row === null) throw new Error(`${title} is in no list`);
  return within(row).getByRole("button");
}

const isHeld = (button: HTMLElement) => button.getAttribute("aria-disabled") === "true";

async function unsubscribeAgent(page: OpenPlace, title: string): Promise<void> {
  const user = userEvent.setup();
  await user.click(buttonIn(page, title));
  const dialog = within(page.container).getByRole("dialog", { name: "Unsubscribe" });
  await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
}

function alertText(page: OpenPlace): string | null {
  const alert = within(page.container).queryByRole("alert");
  return alert === null ? null : (alert.querySelector("p") ?? alert).textContent;
}

function pendingRows({ client }: OpenPlace): (string | null | undefined)[] {
  const pending = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  const rows = within(pending.container)
    .queryAllByRole("listitem")
    .map((row) => row.querySelector("span")?.textContent);
  pending.unmount();
  return rows;
}

function press(button: HTMLElement): Promise<void> {
  return act(async () => button.click());
}

async function retryInPending({ client }: OpenPlace, title = "Planner"): Promise<void> {
  const pending = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  const row = within(pending.container)
    .getAllByRole("listitem")
    .find((item) => item.textContent.includes(` for ${title} from `));
  if (row === undefined) throw new Error(`Pending changes has no row for ${title}`);
  await press(within(row).getByRole("button", { name: "Retry" }));
  pending.unmount();
}

async function reload({ open }: ListPlace, page: OpenPlace): Promise<OpenPlace> {
  reloadKeepingWrites(() => page.close());
  const next = await open();
  act(() => writesOf(next.client).resume("alice"));
  await act(() => replayLedgerIdle());
  return next;
}

const notSaved = ({ saved }: Pick<ListPlace, "saved">) =>
  `Not saved: Unsubscribe requested for Planner from ${saved} — ${NOT_TAKEN}`;

const notConfirmed = ({ saved }: Pick<ListPlace, "saved">, note: string) =>
  `Not confirmed: Unsubscribe requested for Planner from ${saved} — it may have been saved. ${note}`;

function feed(page: OpenPlace, event: DispatchEvent): void {
  act(() => refreshQueries(page.client, eventRefreshTargets(event, "alice")));
}

test.each(LISTS)(
  "$name says requested from the press to the program's report, and what to do meanwhile",
  async (place) => {
    const held = Promise.withResolvers<Response>();
    answer = () => held.promise;
    const page = await place.open();
    const drawnPlace = within(page.container);
    const user = userEvent.setup();
    try {
      expect(drawnPlace.queryByText(NOTE)).toBeNull();
      await user.click(drawnPlace.getByRole("button", { name: "Unsubscribe" }));
      const dialog = drawnPlace.getByRole("dialog", { name: "Unsubscribe" });
      expect(dialog.querySelector("p")?.textContent).toBe(
        `Unsubscribe Planner from ${place.from}? ${WHAT_A_REQUEST_DOES}`
      );
      expect(sent).toEqual([]);
      const confirm = within(dialog).getByRole("button", { name: "Confirm" });
      expect(confirm).toHaveClass("bg-primary");
      expect(within(dialog).getByRole("button", { name: "Cancel" })).not.toHaveClass("bg-primary");
      await user.click(confirm);

      expect(await drawnPlace.findByRole("button", { name: "Requesting…" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      await waitFor(() =>
        expect(sent).toEqual([{ keepalive: true, key: expect.any(String), path: place.path }])
      );
      expect(
        writesOf(page.client)
          .rows()
          .map((write) => write.label)
      ).toEqual([`Unsubscribe requested for Planner from ${place.saved}`]);

      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await act(async () => held.resolve(await taken()));
      expect(await drawnPlace.findByText("Unsubscribe requested")).toBeVisible();
      expect(drawnPlace.queryByRole("button", { name: /unsubscribe|requesting/iu })).toBeNull();
      expect(drawnPlace.getAllByText(NOTE)).toHaveLength(1);
      expect(alertText(page)).toBeNull();
      expect(page.container.textContent).not.toMatch(/unsubscribed/iu);
      expect(sent).toHaveLength(1);

      listed = [];
      feed(
        page,
        subscriptionEvent(
          "subscription.removed",
          { reported: true, request_event_id: 9 },
          place.owner
        )
      );
      await waitFor(() => expect(drawnPlace.queryByText("Unsubscribe requested")).toBeNull());
      expect(drawnPlace.queryByText(NOTE)).toBeNull();
      expect(drawnPlace.queryByText("Planner")).toBeNull();
    } finally {
      await act(async () => held.resolve(await taken()));
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name says that it requests for the pressed agent alone, and takes no press on another until it says how that one ended",
  async (place) => {
    listed = [PLANNER, TESTER];
    const held = Promise.withResolvers<Response>();
    answer = () => held.promise;
    const page = await place.open();
    const user = userEvent.setup();
    const rowOf = (title: string) => {
      const row = within(page.container).getByText(title).closest("li");
      if (row === null) throw new Error(`${title} is in no list`);
      return within(row);
    };
    try {
      await user.click(rowOf("Planner").getByRole("button", { name: "Unsubscribe" }));
      const dialog = within(page.container).getByRole("dialog", { name: "Unsubscribe" });
      await user.click(within(dialog).getByRole("button", { name: "Confirm" }));
      expect(await rowOf("Planner").findByRole("button", { name: "Requesting…" })).toHaveAttribute(
        "aria-disabled",
        "true"
      );
      const other = () => rowOf("Tester").getByRole("button");
      expect(other().textContent).toBe("Unsubscribe");
      expect(other()).toHaveAttribute("aria-disabled", "true");
      for (const title of ["Tester", "Planner"]) {
        await user.click(rowOf(title).getByRole("button"));
        expect(within(page.container).queryByRole("dialog", { name: "Unsubscribe" })).toBeNull();
      }

      listed = [TESTER];
      await act(async () => held.resolve(await refusedWith("SUBSCRIBER_NOT_FOUND", 404)()));
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      await waitFor(() => expect(other()).not.toHaveAttribute("aria-disabled", "true"));
      expect(sent).toHaveLength(1);
    } finally {
      await act(async () => held.resolve(await taken()));
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name takes the button from a second person once another person's request is stored",
  async (place) => {
    const page = await place.open();
    const drawnPlace = within(page.container);
    try {
      expect(drawnPlace.getByRole("button", { name: "Unsubscribe" })).not.toHaveAttribute(
        "aria-disabled",
        "true"
      );
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      feed(page, subscriptionEvent("subscription.remove_requested", {}, place.owner));
      expect(await drawnPlace.findByText("Unsubscribe requested")).toBeVisible();
      expect(drawnPlace.queryByRole("button", { name: "Unsubscribe" })).toBeNull();
      expect(drawnPlace.getAllByText(NOTE)).toHaveLength(1);
      expect(sent).toEqual([]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name says that Dispatch did not take a request for an agent that is not subscribed, and the agent leaves the list",
  async (place) => {
    answer = async () => {
      listed = [];
      return Response.json(
        { code: "SUBSCRIBER_NOT_FOUND", error: "session is not subscribed" },
        { status: 404 }
      );
    };
    const page = await place.open();
    try {
      await confirmUnsubscribe(page, userEvent.setup());
      await waitFor(() => expect(within(page.container).queryByText("Planner")).toBeNull());
      expect(alertText(page)).toBe(NOT_TAKEN);
      expect(sent).toHaveLength(1);
      expect(pendingRows(page)).toEqual([notSaved(place)]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)("$name says that Dispatch did not take a request it refuses", async (place) => {
  answer = async () =>
    Response.json({ code: "NOT_REMOVABLE", error: "a wider topic matches" }, { status: 409 });
  const page = await place.open();
  try {
    await confirmUnsubscribe(page, userEvent.setup());
    await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
    expect(within(page.container).queryByText("Unsubscribe requested")).toBeNull();
  } finally {
    page.close();
  }
});

test.each(LISTS)(
  "$name sends one press under one key, its Retry included, and says when a Retry is a new request",
  async (place) => {
    answer = lost;
    const page = await place.open();
    const retry = () => within(page.container).getByRole("button", { name: "Retry" });
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await confirmUnsubscribe(page, user);
      await stopTheLateWrite(page.client);
      expect(alertText(page)).toBe(`${LOST} ${SAME_KEY}`);
      const repeats = sent.length;
      expect(repeats).toBeGreaterThan(1);

      await press(retry());
      await stopTheLateWrite(page.client);
      expect(sent.length).toBeGreaterThan(repeats);
      expect(new Set(sent.map(({ key }) => key))).toEqual(new Set([sent[0]?.key ?? "no key"]));
      expect(alertText(page)).toBe(`${LOST} ${SAME_KEY}`);

      const underOneKey = sent.length;
      await jump(IDEMPOTENCY_KEY_TTL_MS);
      await press(retry());
      await tick(0);
      expect(sent).toHaveLength(underOneKey);
      expect(alertText(page)).toBe(`${LOST} ${NEW_REQUEST}`);

      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await press(retry());
      await tick(2_000);
      expect(sent).toHaveLength(underOneKey + 1);
      expect(sent.at(-1)).toEqual({
        keepalive: true,
        key: expect.any(String),
        path: place.path,
      });
      expect(sent.at(-1)?.key).not.toBe(sent[0]?.key);
      expect(alertText(page)).toBeNull();
      expect(within(page.container).getByText("Unsubscribe requested")).toBeVisible();
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name's Retry that cannot retire the earlier try says so and sends nothing, and goes once that try is retired",
  async (place) => {
    answer = async () =>
      Response.json({ code: "NOT_REMOVABLE", error: "a wider topic matches" }, { status: 409 });
    const page = await place.open();
    const retry = () => within(page.container).getByRole("button", { name: "Retry" });
    let restore = () => {};
    try {
      await confirmUnsubscribe(page, userEvent.setup());
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      const refused = sent.length;
      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      restore = installRefusingCloses();
      await press(retry());
      await act(() => replayLedgerIdle());
      expect({ alert: alertText(page), sent: sent.length }).toEqual({
        alert: EARLIER_TRY_KEPT_TEXT,
        sent: refused,
      });
      restore();
      restore = () => {};
      await press(retry());
      await waitFor(() => expect(sent).toHaveLength(refused + 1));
      expect(sent.at(-1)?.key).not.toBe(sent[0]?.key);
      await waitFor(() => expect(alertText(page)).toBeNull());
    } finally {
      restore();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name drops the words that the earlier try is kept once that try is discarded",
  async (place) => {
    answer = async () =>
      Response.json({ code: "NOT_REMOVABLE", error: "a wider topic matches" }, { status: 409 });
    const page = await place.open();
    let restore = () => {};
    try {
      await confirmUnsubscribe(page, userEvent.setup());
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      restore = installRefusingCloses();
      await press(within(page.container).getByRole("button", { name: "Retry" }));
      await act(() => replayLedgerIdle());
      expect(alertText(page)).toBe(EARLIER_TRY_KEPT_TEXT);
      restore();
      restore = () => {};
      const writes = writesOf(page.client);
      const refused = writes.rows().find((row) => row.status === "refused");
      let discarded = false;
      act(() => {
        discarded = writes.discard(refused?.id ?? 0);
      });
      expect({ alert: alertText(page), discarded }).toEqual({ alert: null, discarded: true });
    } finally {
      restore();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name drops the words that the earlier try is kept once that try is discarded, also when it draws no refusal since a press on another agent was taken",
  async (place) => {
    listed = [PLANNER, TESTER];
    answer = async () =>
      Response.json({ code: "NOT_REMOVABLE", error: "a wider topic matches" }, { status: 409 });
    const page = await place.open();
    let restore = () => {};
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      answer = taken;
      listed = [PLANNER, { ...TESTER, unsubscribe_requested: true }];
      await unsubscribeAgent(page, "Tester");
      await within(page.container).findByText("Unsubscribe requested");
      await waitFor(() =>
        expect(buttonIn(page, "Planner")).not.toHaveAttribute("aria-disabled", "true")
      );
      expect(alertText(page)).toBeNull();
      restore = installRefusingCloses();
      await unsubscribeAgent(page, "Planner");
      await act(() => replayLedgerIdle());
      expect(alertText(page)).toBe(EARLIER_TRY_KEPT_TEXT);
      restore();
      restore = () => {};
      const writes = writesOf(page.client);
      const refused = writes.rows().find((row) => row.status === "refused");
      let discarded = false;
      act(() => {
        discarded = writes.discard(refused?.id ?? 0);
      });
      expect({ alert: alertText(page), discarded }).toEqual({ alert: null, discarded: true });
    } finally {
      restore();
      page.close();
    }
  }
);

async function keptOverAnotherAgent(page: OpenPlace) {
  const writes = writesOf(page.client);
  await unsubscribeAgent(page, "Tester");
  await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
  const tester = writes.rows().find((row) => row.status === "refused");
  await waitFor(() =>
    expect(buttonIn(page, "Planner")).not.toHaveAttribute("aria-disabled", "true")
  );
  await unsubscribeAgent(page, "Planner");
  await waitFor(() =>
    expect(writes.rows().filter((row) => row.status === "refused")).toHaveLength(2)
  );
  await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
  const refused = sent.length;
  const restore = installRefusingCloses();
  try {
    await press(within(page.container).getByRole("button", { name: "Retry" }));
    await act(() => replayLedgerIdle());
    expect(alertText(page)).toBe(EARLIER_TRY_KEPT_TEXT);
  } finally {
    restore();
  }
  return { refused, tester, writes };
}

async function openRefusingTwoAgents(place: ListPlace): Promise<OpenPlace> {
  listed = [PLANNER, TESTER];
  answer = async () =>
    Response.json({ code: "NOT_REMOVABLE", error: "a wider topic matches" }, { status: 409 });
  return place.open();
}

test.each(LISTS)(
  "$name keeps the words that the earlier try is kept when a refused press on another agent is discarded",
  async (place) => {
    const page = await openRefusingTwoAgents(place);
    try {
      const { refused, tester, writes } = await keptOverAnotherAgent(page);
      let discarded = false;
      act(() => {
        discarded = writes.discard(tester?.id ?? 0);
      });
      expect({ alert: alertText(page), discarded, sent: sent.length }).toEqual({
        alert: EARLIER_TRY_KEPT_TEXT,
        discarded: true,
        sent: refused,
      });
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name shows the refusal of a later Retry from Pending changes of another agent's press in place of the words that the earlier try is kept",
  async (place) => {
    const page = await openRefusingTwoAgents(place);
    try {
      const { refused, tester, writes } = await keptOverAnotherAgent(page);
      let retried = false;
      act(() => {
        retried = writes.retry(tester?.id ?? 0);
      });
      expect(retried).toBe(true);
      await waitFor(() => expect(sent).toHaveLength(refused + 1));
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name's Retry repeats a new press that could not retire a stopped request as a new request under a new key",
  async (place) => {
    answer = lost;
    const page = await place.open();
    let restore = () => {};
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await confirmUnsubscribe(page, user);
      await stopTheLateWrite(page.client);
      expect(alertText(page)).toBe(`${LOST} ${SAME_KEY}`);
      const stopped = sent.length;
      restore = installRefusingCloses();
      await confirmUnsubscribe(page, user);
      await tick(0);
      expect({ alert: alertText(page), sent: sent.length }).toEqual({
        alert: EARLIER_TRY_KEPT_TEXT,
        sent: stopped,
      });
      restore();
      restore = () => {};
      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await press(within(page.container).getByRole("button", { name: "Retry" }));
      await tick(2_000);
      expect(sent).toHaveLength(stopped + 1);
      expect(sent.at(-1)?.key).not.toBe(sent[0]?.key);
      expect(alertText(page)).toBeNull();
    } finally {
      restore();
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name takes a repeat answered KEY_COMMITTED as a request that was sent",
  async (place) => {
    answer = lost;
    const page = await place.open();
    try {
      jest.useFakeTimers();
      await confirmUnsubscribe(page, userOnFakeClock());
      await tick(0);
      expect(sent).toHaveLength(1);
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      answer = async () =>
        Response.json({ code: "KEY_COMMITTED", error: "already made" }, { status: 409 });
      await tick(5_000);
      expect(sent).toHaveLength(2);
      expect(sent[1]?.key).toBe(sent[0]?.key ?? "no key");
      expect(alertText(page)).toBeNull();
      expect(within(page.container).getByText("Unsubscribe requested")).toBeVisible();
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(
  LISTS.flatMap((place) =>
    [
      { code: "SESSION_SCOPE", outcome: "may have been saved", status: 403 },
      { code: "ISSUE_NOT_FOUND", outcome: "may have been saved", status: 404 },
      { code: "NOT_REMOVABLE", outcome: "was not taken", status: 409 },
      { code: "SUBSCRIBER_NOT_FOUND", outcome: "was not taken", status: 404 },
    ].map((refusal) => ({ ...place, refusal }))
  )
)(
  "$name says that a request $refusal.outcome where Dispatch refuses its repeat with $refusal.code after a lost answer",
  async ({ refusal: { code, outcome, status }, ...place }) => {
    answer = lost;
    const page = await place.open();
    try {
      jest.useFakeTimers();
      await confirmUnsubscribe(page, userOnFakeClock());
      await tick(0);
      expect(sent).toHaveLength(1);
      const taken = outcome === "may have been saved";
      answer = (taken ? refusedBeforeKey : refusedWith)(code, status);
      await tick(5_000);
      expect(sent).toHaveLength(2);
      expect(alertText(page)).toBe(taken ? `${LOST} ${NEW_REQUEST}` : NOT_TAKEN);
      const row = taken ? notConfirmed(place, NEW_REQUEST) : notSaved(place);
      expect(pendingRows(page)).toEqual([row]);
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name still says that a request may have been saved where the Retry after a refused repeat is refused too",
  async (place) => {
    answer = lost;
    const page = await place.open();
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await confirmUnsubscribe(page, user);
      await tick(0);
      answer = refusedBeforeKey("SESSION_SCOPE", 403);
      await tick(5_000);
      expect(alertText(page)).toBe(`${LOST} ${NEW_REQUEST}`);
      const first = sent.length;
      answer = refusedWith("SUBSCRIBER_NOT_FOUND", 404);
      await press(within(page.container).getByRole("button", { name: "Retry" }));
      await tick(1_000);
      expect(sent).toHaveLength(first + 1);
      expect(sent.at(-1)?.key).not.toBe(sent[0]?.key);
      expect(alertText(page)).toBe(`${LOST} ${NEW_REQUEST}`);
      expect(pendingRows(page)).toEqual([notConfirmed(place, NEW_REQUEST)]);
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name still says after a reload that a request may have been saved, until a Retry in Pending changes is taken",
  async (place) => {
    answer = lost;
    let page = await place.open();
    try {
      jest.useFakeTimers();
      try {
        await confirmUnsubscribe(page, userOnFakeClock());
        await tick(0);
        answer = refusedBeforeKey("SESSION_SCOPE", 403);
        await tick(5_000);
      } finally {
        realClock();
      }
      page = await reload(place, page);
      expect(alertText(page)).toBe(`${LOST} ${NEW_REQUEST}`);
      expect(pendingRows(page)).toEqual([notConfirmed(place, NEW_REQUEST)]);

      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await retryInPending(page);
      await within(page.container).findByText("Unsubscribe requested");
      expect(alertText(page)).toBeNull();
      expect(pendingRows(page)).toEqual([]);
      expect(distinctSends()).toHaveLength(2);
    } finally {
      page.close();
    }
  }
);

test.each([
  {
    answers: [refusedWith("NOT_REMOVABLE", 409)],
    ending: "was refused at its only send",
    row: notSaved(ON_ISSUE),
  },
  {
    answers: [lost, refusedWith("NOT_REMOVABLE", 409)],
    ending: "got no answer and was then refused under its key",
    row: notSaved(ON_ISSUE),
  },
  {
    answers: [lost, refusedBeforeKey("SESSION_SCOPE", 403), refusedWith("NOT_REMOVABLE", 409)],
    ending: "may have been saved and whose Retry under a new key was refused",
    row: notConfirmed(ON_ISSUE, NEW_REQUEST),
  },
  {
    answers: [lost, refusedBeforeKey("SESSION_SCOPE", 403), lost],
    ending: "may have been saved and whose Retry under a new key got no answer",
    row: notConfirmed(ON_ISSUE, PERHAPS_NEW),
  },
])(
  "Pending changes says the same before and after a reload of a press that $ending",
  async ({ answers: [first, repeat, retried], row }) => {
    const place = { ...ON_ISSUE, name: "the issue page's header", open: openHeader };
    answer = first ?? lost;
    let page = await place.open();
    try {
      jest.useFakeTimers();
      try {
        await confirmUnsubscribe(page, userOnFakeClock());
        await tick(0);
        if (repeat !== undefined) {
          answer = repeat;
          await tick(5_000);
        }
        if (retried !== undefined) {
          answer = retried;
          await press(within(page.container).getByRole("button", { name: "Retry" }));
          await tick(1_000);
        }
        if (retried === lost) await stopTheLateWrite(page.client);
        expect(pendingRows(page)).toEqual([row]);
      } finally {
        realClock();
      }
      expect(distinctSends()).toHaveLength(retried === undefined ? 1 : 2);
      page = await reload(place, page);
      expect(pendingRows(page)).toEqual([row]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name says that a request was not taken once a Retry in Pending changes under the same key proves it",
  async (place) => {
    answer = lost;
    const page = await place.open();
    try {
      jest.useFakeTimers();
      await confirmUnsubscribe(page, userOnFakeClock());
      await stopTheLateWrite(page.client);
      expect(alertText(page)).toBe(`${LOST} ${SAME_KEY}`);
      expect(pendingRows(page)).toEqual([notConfirmed(place, SAME_KEY)]);
      answer = refusedWith("SUBSCRIBER_NOT_FOUND", 404);
      await retryInPending(page);
      await tick(1_000);
      expect(alertText(page)).toBe(NOT_TAKEN);
      expect(pendingRows(page)).toEqual([notSaved(place)]);
      expect(distinctSends()).toHaveLength(1);
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name takes no press on another agent while a press from before a reload is still out",
  async (place) => {
    listed = [PLANNER, TESTER];
    answer = lost;
    let page = await place.open();
    const buttonOf = (title: string) => buttonIn(page, title);
    const held = Promise.withResolvers<Response>();
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(sent).toHaveLength(1));
      answer = () => held.promise;
      page = await reload(place, page);
      expect(buttonOf("Planner")).toHaveTextContent("Requesting…");
      expect(buttonOf("Tester")).toHaveTextContent(/^Unsubscribe$/u);
      expect(buttonOf("Tester")).toHaveAttribute("aria-disabled", "true");

      listed = [{ ...PLANNER, unsubscribe_requested: true }, TESTER];
      await act(async () => held.resolve(await taken()));
      await within(page.container).findByText("Unsubscribe requested");
      await waitFor(() => expect(buttonOf("Tester")).not.toHaveAttribute("aria-disabled", "true"));
      expect(distinctSends()).toHaveLength(1);
    } finally {
      await act(async () => held.resolve(await taken()));
      page.close();
    }
  }
);

const ENDINGS = [
  { ending: "taken", ends: taken, rows: 0 },
  { ending: "refused with a 404", ends: refusedWith("SUBSCRIBER_NOT_FOUND", 404), rows: 1 },
] as const;

test.each(LISTS.flatMap((place) => ENDINGS.map((ending) => ({ ...ending, ...place }))))(
  "$name, closed while its press is out, has its list read once when the press is $ending",
  async ({ ends, rows, ...place }) => {
    const held = Promise.withResolvers<Response>();
    answer = () => held.promise;
    const page = await place.open();
    const reads = jest.fn(async () => listed);
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(sent).toHaveLength(1));
      page.close();
      const stopReading = new QueryObserver(page.client, {
        queryFn: reads,
        queryKey: ["subscribers", place.owner.issue_key ?? place.owner.artifact_id],
        staleTime: Number.POSITIVE_INFINITY,
      }).subscribe(() => {});
      expect(reads).not.toHaveBeenCalled();

      held.resolve(await ends());
      await waitFor(() => expect(writesOf(page.client).rows().filter(isLive)).toEqual([]));
      await waitFor(() => expect(page.client.isFetching()).toBe(0));
      expect(reads).toHaveBeenCalledTimes(1);
      expect(writesOf(page.client).rows()).toHaveLength(rows);
      stopReading();
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name offers the agent no second press between the answer to a press from before a reload and the list's next read",
  async (place) => {
    answer = lost;
    let page = await place.open();
    const held = Promise.withResolvers<Response>();
    const read = Promise.withResolvers<void>();
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(sent).toHaveLength(1));
      answer = () => held.promise;
      page = await reload(place, page);
      for (const reads of [api.getIssueSubscribers, api.getArtifactSubscribers]) {
        if (!("mockImplementation" in reads)) continue;
        (reads as Mock<() => Promise<Subscriber[]>>).mockImplementation(async () => {
          await read.promise;
          return listed;
        });
      }

      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await act(async () => held.resolve(await taken()));
      await waitFor(() => expect(writesOf(page.client).rows()).toEqual([]));
      expect(buttonIn(page, "Planner")).toHaveTextContent("Requesting…");
      expect(buttonIn(page, "Planner")).toHaveAttribute("aria-disabled", "true");

      await act(async () => read.resolve());
      await within(page.container).findByText("Unsubscribe requested");
      expect(distinctSends()).toHaveLength(1);
    } finally {
      await act(async () => {
        held.resolve(await taken());
        read.resolve();
      });
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name says that a press was refused as soon as Pending changes does, before the list is read again",
  async (place) => {
    const read = Promise.withResolvers<void>();
    answer = refusedWith("NOT_REMOVABLE", 409);
    const page = await place.open();
    try {
      for (const reads of [api.getIssueSubscribers, api.getArtifactSubscribers]) {
        if (!("mockImplementation" in reads)) continue;
        (reads as Mock<() => Promise<Subscriber[]>>).mockImplementation(async () => {
          await read.promise;
          return listed;
        });
      }
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(pendingRows(page)).toEqual([notSaved(place)]));
      expect(alertText(page)).toBe(NOT_TAKEN);
      expect(buttonIn(page, "Planner")).toHaveTextContent("Unsubscribe");
    } finally {
      await act(async () => read.resolve());
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name puts a second press on an agent in the place of its refused one",
  async (place) => {
    answer = refusedWith("NOT_REMOVABLE", 409);
    const page = await place.open();
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(sent).toHaveLength(2));
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      expect(pendingRows(page)).toEqual([notSaved(place)]);

      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await unsubscribeAgent(page, "Planner");
      await within(page.container).findByText("Unsubscribe requested");
      expect(alertText(page)).toBeNull();
      expect(pendingRows(page)).toEqual([]);
      expect(distinctSends()).toHaveLength(3);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name sends a second press under a key of its own after a stopped one, which Dispatch may have carried out before the agent followed again",
  async (place) => {
    answer = lost;
    const page = await place.open();
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await confirmUnsubscribe(page, user);
      await stopTheLateWrite(page.client);
      expect(alertText(page)).toBe(`${LOST} ${SAME_KEY}`);
      const [first] = distinctSends();

      await confirmUnsubscribe(page, user);
      await stopTheLateWrite(page.client);
      expect(distinctSends()).toEqual([first, { key: expect.any(String), path: place.path }]);
      expect(alertText(page)).toBe(`${LOST} ${PERHAPS_NEW}`);
      expect(pendingRows(page)).toEqual([notConfirmed(place, PERHAPS_NEW)]);

      answer = taken;
      listed = [{ ...PLANNER, unsubscribe_requested: true }];
      await press(within(page.container).getByRole("button", { name: "Retry" }));
      await tick(2_000);
      expect(distinctSends()).toHaveLength(2);
      expect(alertText(page)).toBeNull();
      expect(pendingRows(page)).toEqual([]);
    } finally {
      realClock();
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name draws no older refusal once a press on another agent is taken, and Pending changes keeps it",
  async (place) => {
    listed = [PLANNER, TESTER];
    answer = refusedWith("NOT_REMOVABLE", 409);
    const page = await place.open();
    try {
      await unsubscribeAgent(page, "Planner");
      await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
      answer = taken;
      listed = [PLANNER, { ...TESTER, unsubscribe_requested: true }];
      await unsubscribeAgent(page, "Tester");
      await within(page.container).findByText("Unsubscribe requested");
      await waitFor(() =>
        expect(buttonIn(page, "Planner")).not.toHaveAttribute("aria-disabled", "true")
      );
      expect(alertText(page)).toBeNull();
      expect(pendingRows(page)).toEqual([notSaved(place)]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name draws no refusal older than a press it has seen taken, whichever of three Retries is answered last",
  async (place) => {
    const reviewer: Subscriber = { ...PLANNER, session_id: "00112233445566ff", title: "Reviewer" };
    listed = [TESTER, PLANNER, reviewer];
    answer = refusedWith("NOT_REMOVABLE", 409);
    const page = await place.open();
    try {
      for (const { title } of listed) {
        await unsubscribeAgent(page, title);
        await waitFor(() => expect(alertText(page)).toBe(NOT_TAKEN));
        await waitFor(() => expect(isHeld(buttonIn(page, "Planner"))).toBe(false));
      }
      const answers = new Map<string, ReturnType<typeof Promise.withResolvers<Response>>>();
      answer = () => {
        const held = Promise.withResolvers<Response>();
        answers.set(sent.at(-1)?.path.split("/").at(-1) ?? "", held);
        return held.promise;
      };
      const settle = async (agent: Subscriber, response: Promise<Response>) => {
        await act(async () => answers.get(agent.session_id)?.resolve(await response));
      };
      for (const { title } of listed) await retryInPending(page, title);
      expect([...answers.keys()]).toEqual(listed.map((agent) => agent.session_id));

      await settle(
        PLANNER,
        Promise.resolve(Response.json({ code: "NOT_REMOVABLE", error: "refused" }, { status: 409 }))
      );
      await settle(reviewer, taken());
      await settle(TESTER, taken());
      await waitFor(() => expect(isHeld(buttonIn(page, "Planner"))).toBe(false));
      expect(alertText(page)).toBeNull();
      expect(pendingRows(page)).toEqual([notSaved(place)]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS)(
  "$name says that a press never went out where the page closed before it did",
  async (place) => {
    keepUnsentPress(place);
    const page = await place.open();
    try {
      act(() => writesOf(page.client).resume("alice"));
      expect(alertText(page)).toBe(
        `Not sent: this page was closed before your unsubscribe request went out. ${SAME_KEY}`
      );
      expect(pendingRows(page)).toEqual([
        `Not saved: Unsubscribe requested for Planner from ${place.saved} — this page was closed before it went out. ${SAME_KEY}`,
      ]);
      expect(sent).toEqual([]);
    } finally {
      page.close();
    }
  }
);

test.each(LISTS.filter(({ open }) => open === openHeader || open === openDocument))(
  "$name hands the focus on where the read after a request takes 45 seconds, once it takes the button away",
  async ({ open }) => {
    const read = Promise.withResolvers<Subscriber[]>();
    answer = taken;
    const page = await open();
    const stopFixup = emulateChromiumFocusFixup();
    try {
      const drawnPlace = within(page.container);
      const button = drawnPlace.getByRole("button", { name: "Unsubscribe" });
      jest.useFakeTimers();
      const user = userOnFakeClock();
      act(() => button.focus());
      await user.keyboard("{Enter}");
      const dialog = drawnPlace.getByRole("dialog", { name: "Unsubscribe" });
      act(() => within(dialog).getByRole("button", { name: "Confirm" }).focus());
      mocks.push(
        spyOn(api, "getIssueSubscribers").mockImplementation(() => read.promise),
        spyOn(api, "getArtifactSubscribers").mockImplementation(() => read.promise)
      );
      await user.keyboard("{Enter}");
      await tick(45_000, 1_000);
      expect(sent).toHaveLength(1);
      expect(document.activeElement).toBe(button);

      await act(async () => read.resolve([]));
      await tick(1_000);
      expect(button).not.toBeInTheDocument();
      expect(document.activeElement).not.toBe(document.body);
    } finally {
      read.resolve([]);
      realClock();
      stopFixup();
      page.close();
    }
  }
);

test.each(LISTS)("$name lists an agent with an open request first", async (place) => {
  listed = [TESTER, { ...PLANNER, unsubscribe_requested: true }];
  const page = await place.open();
  try {
    await within(page.container).findByText("Unsubscribe requested");
    const rows = [...page.container.querySelectorAll("li")].map((row) => row.textContent ?? "");
    const order = rows.flatMap((row) => /Planner|Tester/u.exec(row)?.[0] ?? []);
    expect(order).toEqual(["Planner", "Tester"]);
  } finally {
    page.close();
  }
});

test.each([
  ["the usual note, and the Retry goes under the key of the press", 0, SAME_KEY, true],
  [
    "that a Retry makes a new request once the key has run out",
    IDEMPOTENCY_KEY_TTL_MS,
    NEW_REQUEST,
    false,
  ],
] as const)(
  "after a reload, a press whose answer got lost says %s",
  async (_says, age, note, same) => {
    answer = lost;
    const page = await openDocument();
    let reloaded: RenderResult | undefined;
    try {
      jest.useFakeTimers();
      const user = userOnFakeClock();
      await confirmUnsubscribe(page, user);
      await tick(SEND_DEADLINE_MS + 1_000);
      const key = sent[0]?.key ?? "no key";
      reloadKeepingWrites(page.close, KEPT_SEND_RESUME_MS + 1);
      await jump(age);
      const before = sent.length;
      answer = taken;
      const client = signedInClient();
      reloaded = render(
        <QueryClientProvider client={client}>
          <PendingWritesIndicator />
        </QueryClientProvider>
      );
      act(() => writesOf(client).resume("alice"));
      expect(
        screen.getByText(
          `Not confirmed: Unsubscribe requested for Planner from Design notes — it may have been saved. ${note}`
        )
      ).toBeVisible();
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(sent.slice(before)).toEqual([
        { keepalive: true, key: expect.any(String), path: ON_DOCUMENT.path },
      ]);
      expect(sent.at(-1)?.key === key).toBe(same);
    } finally {
      realClock();
      reloaded?.unmount();
      page.close();
    }
  }
);

type EarlierPress = Pick<ListPlace, "name" | "owner" | "path" | "saved">;

const EARLIER_PRESSES: EarlierPress[] = [
  { ...ON_ISSUE, name: "the issue page, its Details or a question on an issue" },
  { ...ON_DOCUMENT, name: "a project document", saved: "Design notes" },
  { ...ON_DOCUMENT, name: "a question on a document", saved: "this document" },
];

function keepEarlierPress(
  { owner, path, saved }: EarlierPress,
  state: KeptState,
  pressedAgo = 0
): void {
  const key = newSendKey();
  const kept = {
    carried: "DELETE",
    detail: null,
    issue: owner.issue_key,
    key,
    keyed: false,
    kind: "write",
    label: `Planner unsubscribed from ${saved}`,
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now() - pressedAgo,
    request: { method: "DELETE", path: path.replace("/api/v2/", "/api/v1/") },
    sent: true,
    state,
    target: null,
    version: 1,
  };
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
}

async function takeUpKeptWrites(): Promise<RenderResult> {
  const client = signedInClient();
  const view = render(
    <QueryClientProvider client={client}>
      <PendingWritesIndicator />
    </QueryClientProvider>
  );
  act(() => writesOf(client).resume("alice"));
  await act(() => replayLedgerIdle());
  return view;
}

function keepUnsentPress({ owner, path, saved }: ListPlace): void {
  const key = newSendKey();
  const kept = {
    carried: null,
    detail: null,
    issue: owner.issue_key,
    key,
    keyed: true,
    kind: "unsubscribe",
    label: `Unsubscribe requested for Planner from ${saved}`,
    login: "alice",
    made: "saved",
    presentation: "indicator",
    pressedAt: Date.now() - KEPT_SEND_RESUME_MS - 1,
    request: { method: "DELETE", path, underKey: true },
    sent: false,
    state: { status: "sending" },
    subject: `subscribers:${owner.issue_key ?? owner.artifact_id}`,
    target: null,
    version: 1,
  };
  window.sessionStorage.setItem(`dispatch.write:${key}`, JSON.stringify(kept));
}

const pendingLines = () =>
  screen.queryAllByRole("listitem").map((row) => row.querySelector("span")?.textContent);

const distinctSends = () => [
  ...new Map(sent.map(({ key, path }) => [`${key} ${path}`, { key, path }])).values(),
];

test.each(EARLIER_PRESSES)(
  "a press that the earlier release kept from $name is requested once by all its repeats, reloads included",
  async (press) => {
    answer = lost;
    keepEarlierPress(press, { status: "sending" });
    let page: RenderResult | undefined;
    try {
      jest.useFakeTimers();
      const oneRequest = [{ key: expect.any(String), path: press.path }];
      const stillSending = {
        lines: [`Unsubscribe requested for Planner from ${press.saved}`],
        sends: oneRequest,
      };
      page = await takeUpKeptWrites();
      await tick(SEND_DEADLINE_MS + 1_000);
      const repeats = sent.length;
      expect(repeats).toBeGreaterThan(1);
      expect({ lines: pendingLines(), sends: distinctSends() }).toEqual(stillSending);

      reloadKeepingWrites(page.unmount);
      page = await takeUpKeptWrites();
      await tick(SEND_DEADLINE_MS + 1_000);
      expect(sent.length).toBeGreaterThan(repeats);
      expect({ lines: pendingLines(), sends: distinctSends() }).toEqual(stillSending);

      answer = taken;
      await tick(MAX_BACKOFF_MS);
      expect({ lines: pendingLines(), sends: distinctSends() }).toEqual({
        lines: [],
        sends: oneRequest,
      });
    } finally {
      realClock();
      page?.unmount();
    }
  }
);

test.each([
  ["SUBSCRIBER_NOT_FOUND", 404],
  ["NOT_REMOVABLE", 409],
  ["SESSION_SCOPE", 403],
] as const)(
  "a press that the earlier release kept may have been saved, also after two reloads, where Dispatch refuses its repeat with %s",
  async (code, status) => {
    const line = `Not confirmed: Unsubscribe requested for Planner from CORE-1 — it may have been saved. ${NEW_REQUEST}`;
    answer = lost;
    keepEarlierPress({ ...ON_ISSUE, name: "the issue page" }, { status: "sending" });
    let page: RenderResult | undefined;
    try {
      jest.useFakeTimers();
      page = await takeUpKeptWrites();
      await tick(1_000);
      expect(sent.length).toBeGreaterThan(0);

      reloadKeepingWrites(page.unmount);
      answer = refusedWith(code, status);
      page = await takeUpKeptWrites();
      await tick(MAX_BACKOFF_MS);
      expect(pendingLines()).toEqual([line]);

      reloadKeepingWrites(page.unmount);
      page = await takeUpKeptWrites();
      expect(pendingLines()).toEqual([line]);
    } finally {
      realClock();
      page?.unmount();
    }
  }
);

test("a press that the earlier release kept, and that the reader stops here, says that its Retry can make a new request, and the Retry keeps the key", async () => {
  answer = lost;
  keepEarlierPress({ ...ON_ISSUE, name: "the issue page" }, { status: "sending" });
  const client = signedInClient();
  const drawPending = () =>
    render(
      <QueryClientProvider client={client}>
        <PendingWritesIndicator />
      </QueryClientProvider>
    );
  try {
    jest.useFakeTimers();
    act(() => writesOf(client).resume("alice"));
    await act(() => replayLedgerIdle());
    const page = drawPending();
    await stopTheLateWrite(client);
    expect(pendingLines()).toEqual([notConfirmed(ON_ISSUE, PERHAPS_NEW)]);
    answer = taken;
    await userOnFakeClock().click(screen.getByRole("button", { name: "Retry" }));
    await tick(1_000);
    expect(pendingLines()).toEqual([]);
    expect(distinctSends()).toHaveLength(1);
    page.unmount();
  } finally {
    realClock();
  }
});

test.each<[string, KeptState, string]>([
  [
    "that got no answer may have been saved, and that a Retry makes a new request",
    { status: "sending" },
    `Not confirmed: Unsubscribe requested for Planner from Design notes — it may have been saved. ${NEW_REQUEST}`,
  ],
  [
    "that the reader stopped may have been saved, and that a Retry makes a new request",
    { refusal: { kind: "stopped" }, status: "refused" },
    `Not confirmed: Unsubscribe requested for Planner from Design notes — it may have been saved. ${NEW_REQUEST}`,
  ],
  [
    "whose repeat Dispatch refused from the earlier page may have been saved, and that a Retry makes a new request",
    {
      refusal: {
        code: "EARLIER_PAGE_REFUSED",
        kind: "api",
        message:
          'This page is out of date: it would say "unsubscribed" for what is only a request.',
        status: 409,
      },
      status: "refused",
    },
    `Not confirmed: Unsubscribe requested for Planner from Design notes — it may have been saved. ${NEW_REQUEST}`,
  ],
])(
  "after a reload, a press that the earlier release kept says that a request %s",
  async (_says, state, line) => {
    answer = lost;
    keepEarlierPress(
      { ...ON_DOCUMENT, name: "a project document", saved: "Design notes" },
      state,
      KEPT_SEND_RESUME_MS + 1
    );
    let page: RenderResult | undefined;
    try {
      jest.useFakeTimers();
      page = await takeUpKeptWrites();
      expect(pendingLines()).toEqual([line]);
      reloadKeepingWrites(page.unmount);
      page = await takeUpKeptWrites();
      expect(pendingLines()).toEqual([line]);
      expect(sent).toEqual([]);

      const user = userOnFakeClock();
      await user.click(screen.getByRole("button", { name: "Retry" }));
      await tick(5_000);
      answer = taken;
      await tick(MAX_BACKOFF_MS);
      expect(pendingLines()).toEqual([]);
      expect(sent.length).toBeGreaterThan(1);
      expect(distinctSends()).toEqual([{ key: expect.any(String), path: ON_DOCUMENT.path }]);
    } finally {
      realClock();
      page?.unmount();
    }
  }
);
