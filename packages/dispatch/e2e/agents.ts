import { setTimeout as sleep } from "node:timers/promises";
import {
  DELIVERY_CAPABILITIES,
  type IssueCollaborators,
  type LegionRole,
  type Message,
  roleToken,
  type TmuxPlace,
} from "@legion/contracts";
import type { BroadcastCreated, CreateBroadcastV2Input } from "@legion/contracts/dispatch-api-v2";
import {
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response as PlaywrightResponse,
} from "@playwright/test";
import { CONTROL } from "../web/src/components/control-names";
import type { AgentGroup } from "../web/src/features/agents/agent-groups";
import { issueProject } from "../web/src/lib/issue-key";
import {
  ApiError,
  type ApiOptions,
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  listAgents,
  patchIssue,
  publishAgentStreamFrame,
  putIssueRoleHolders,
  replyToMessageDelivery,
} from "./api";
import { control, controlRow, openFilterPanel } from "./filters";
import { harnessPorts } from "./harness-ports";
import { type KeyedWrite, keyedWrite, watchWrites } from "./keyed-writes";
import { sessionIds } from "./session-ids";
import { clickExpandedControl, expandedState, setExpanded } from "./settled";

export interface FakeSession {
  session_id: string;
  title: string;
  dir?: string;
  machine_id?: string;
  host?: string;
  tmux_place?: TmuxPlace;
  roles?: string[];
  capabilities?: string[];
  last_seen?: number;
  port?: number;
  topics?: string[];
}

async function fixtureRequest(
  path: string,
  method: "GET" | "PATCH" | "PUT",
  body?: object,
  port: number = harnessPorts().fakeEnvoy.port
): Promise<Response> {
  const response = await fetch(`http://127.0.0.1:${port}${path}`, {
    body: body === undefined ? undefined : JSON.stringify(body),
    headers: body === undefined ? undefined : { "Content-Type": "application/json" },
    method,
  });
  if (!response.ok) {
    throw new Error(`${method} ${path} failed: ${response.status} ${await response.text()}`);
  }
  return response;
}

export async function resetFakeEnvoy(port?: number): Promise<void> {
  await fixtureRequest("/__fixture/reset", "PUT", undefined, port);
}

export async function setLiveSessions(rows: FakeSession[], port?: number): Promise<void> {
  await fixtureRequest("/__fixture/sessions", "PUT", rows, port);
}

export function listedSession(sessionID: string, title: string): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: `/workspaces/${title.toLowerCase()}`,
    last_seen: Date.now() - 5_000,
    machine_id: `${title.toLowerCase()}-host`,
    roles: [title.toLowerCase()],
    session_id: sessionID,
    title,
  };
}

export function boxSession(
  sessionID: string,
  title: string,
  fields: Partial<FakeSession> = {}
): FakeSession {
  return {
    capabilities: ["aside", "btw"],
    dir: `/srv/${sessionID}`,
    machine_id: "box-1",
    roles: [],
    session_id: sessionID,
    title,
    ...fields,
  };
}

export async function seedUnreadReply(sessionID: string, body = "Done and gone."): Promise<string> {
  const asked = await createAgentMessage(sessionID, {
    body: "How far along?",
    delivery: "aside",
  });
  const reply = (await replyToMessageDelivery(
    asked.id,
    { attempt: 1, body },
    { id: sessionID, kind: "session" }
  )) as Message;
  return reply.created_at;
}

export async function setSessionSendStatus(
  sessionID: string,
  status: 200 | 404 | 503
): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_status: status,
  });
}

export async function setSessionSendDelay(sessionID: string, ms: number): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_delay_ms: ms,
  });
}

export async function seedCommands(
  session: FakeSession,
  commands: readonly Readonly<Record<string, unknown>>[],
  beside: readonly FakeSession[] = []
): Promise<void> {
  await setLiveSessions([...beside, session]);
  const { session_id } = session;
  await publishAgentStreamFrame(
    session_id,
    { frames: [{ commands, kind: "commands", seq: 1, v: 1 }], session_id, v: 1 },
    "replay"
  );
}

export type SessionRecord = "present" | "absent" | "unreadable";

export async function setSessionLive(sessionID: string, live: boolean): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { live });
}

export async function setSessionRecord(sessionID: string, record: SessionRecord): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { record });
}

export async function setSessionStopped(sessionID: string, stopped: boolean): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    stopped,
  });
}

export async function setSessionSendState(
  sessionID: string,
  sendState: "connected" | "stopped"
): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_state: sendState,
  });
}

export type SessionState = "live" | "unresponsive";

export async function setSessionState(sessionID: string, state: SessionState): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { state });
}

export async function setSessionLastSeen(sessionID: string, lastSeen: number): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    last_seen: lastSeen,
  });
}

const listenerTries = 3;
const refusalKeptMs = 5_000;

export async function listAgentsOnceEnvoyAnswers(
  options: ApiOptions,
  wait: (ms: number) => Promise<unknown> = sleep
) {
  for (let tried = 1; ; tried++) {
    try {
      return await listAgents(options);
    } catch (error) {
      const silent = error instanceof ApiError && error.code === "ENVOY_UNAVAILABLE";
      if (!silent || tried === listenerTries) throw error;
      await wait(refusalKeptMs);
    }
  }
}

export type ListsState = "ok" | "refilling" | "down";

export async function setListsState(
  state: ListsState,
  options: { retryAfterSeconds?: number } = {}
): Promise<void> {
  await fixtureRequest("/__fixture/lists", "PUT", {
    state,
    ...(options.retryAfterSeconds === undefined
      ? {}
      : { retry_after_seconds: options.retryAfterSeconds }),
  });
}

export async function pollAgentListEvery(context: BrowserContext, pollMs: number): Promise<void> {
  await context.addInitScript((ms) => {
    Reflect.set(window, "__dispatchAgentRegistryPollMs", ms);
  }, pollMs);
}

const PAGE_TIME_STEP_MS = 10_000;

const PAGE_READ_INTERVALS = [50, 50, 100, 200, 500];

const PAGE_HOLD_LEAD_MS = 1_000;

export async function spendPageTime(page: Page, ms: number): Promise<void> {
  await page.clock.fastForward(ms);
  await page.clock.setSystemTime(Date.now());
}

export async function spendPageTimeUntil(
  page: Page,
  ready: () => Promise<boolean>,
  message: string
): Promise<void> {
  await expect
    .poll(
      async () => {
        if (await ready()) return true;
        await spendPageTime(page, PAGE_TIME_STEP_MS);
        return false;
      },
      { intervals: PAGE_READ_INTERVALS, message }
    )
    .toBe(true);
}

export async function holdPageClockWhen(
  page: Page,
  ready: () => Promise<boolean>,
  message: string
): Promise<void> {
  let held = false;
  await expect
    .poll(
      async () => {
        const shown = await ready();
        if (held && shown) return true;
        if (held) {
          await page.clock.resume();
          held = false;
        } else if (shown) {
          await page.clock.pauseAt((await page.evaluate(() => Date.now())) + PAGE_HOLD_LEAD_MS);
          held = true;
        } else {
          await spendPageTime(page, PAGE_TIME_STEP_MS);
        }
        return false;
      },
      { intervals: PAGE_READ_INTERVALS, message }
    )
    .toBe(true);
}

export function issueRoleToken(issue: string, role: LegionRole): string {
  return roleToken(issueProject(issue).toLowerCase(), issue, role);
}

export const liveTester = "e2e-live-tester";
export const oldReviewer = "e2e-old-reviewer";
export const newReviewer = "e2e-new-reviewer";
export const oldImplementer = "e2e-old-implementer";

export function asLegionSession(sessionId: string, role: LegionRole, issueKey: string) {
  return {
    actor: {
      id: sessionId,
      kind: "session" as const,
      origin: { session_title: `Legion ${role} · ${issueKey}` },
    },
    as: "agent" as const,
  };
}

export async function publishRoleHolderHistory(issueKey: string): Promise<void> {
  await putIssueRoleHolders(issueKey, [{ role: "implementer", session: oldImplementer }]);
  await createComment(
    issueKey,
    { body: "The fix is in." },
    asLegionSession(oldImplementer, "implementer", issueKey)
  );
  await putIssueRoleHolders(issueKey, [{ role: "tester", session: liveTester }]);
  await putIssueRoleHolders(issueKey, [
    { role: "tester", session: liveTester },
    { role: "reviewer", session: oldReviewer },
  ]);
  await createComment(
    issueKey,
    { body: "A first review." },
    asLegionSession(oldReviewer, "reviewer", issueKey)
  );
  await putIssueRoleHolders(issueKey, [
    { role: "tester", session: liveTester },
    { role: "reviewer", session: newReviewer },
  ]);
  await createComment(
    issueKey,
    { body: "A second review." },
    asLegionSession(newReviewer, "reviewer", issueKey)
  );
}

export interface CollaboratorsFixture {
  readonly issueKey: string;
  readonly tokens: Readonly<Record<"implementer" | "reviewer" | "tester", string>>;
}

export async function seedCollaboratorsFixture(): Promise<CollaboratorsFixture> {
  await createProject({ key: "E2E", name: "Collaborators" });
  const issue = await createIssue({
    project: "E2E",
    spec: "The quick brown fox jumps over the lazy dog.",
    title: "Asked after it closed",
  });
  const issueKey = issue.key;
  await patchIssue(issueKey, { assignee: "alice" });
  await createComment(issueKey, { body: "Bob was here before the close" }, { login: "bob" });
  await createMessage(issueKey, { body: "Bob's question" }, { login: "bob" });

  await publishRoleHolderHistory(issueKey);
  await patchIssue(issueKey, { status: "done" }, { login: "bob" });

  const token = (role: LegionRole) => issueRoleToken(issueKey, role);
  await setLiveSessions([
    {
      capabilities: ["aside", "btw", "steer"],
      roles: [token("tester")],
      session_id: liveTester,
      title: `Legion tester · ${issueKey}`,
    },
    { session_id: oldReviewer, title: `Legion reviewer · ${issueKey}` },
    { session_id: newReviewer, title: `Legion reviewer · ${issueKey}` },
    { session_id: oldImplementer, title: `Legion implementer · ${issueKey}` },
  ]);
  for (const stopped of [oldReviewer, newReviewer, oldImplementer]) {
    await setSessionRecord(stopped, "absent");
  }
  return {
    issueKey,
    tokens: {
      implementer: token("implementer"),
      reviewer: token("reviewer"),
      tester: token("tester"),
    },
  };
}

export function collaboratorRowNameSelector(sessionId: string): string {
  return `[data-collaborator] [data-agent-name="${sessionId}"]`;
}

export async function expectCollaboratorsWhileListenerDown(
  response: Promise<PlaywrightResponse>,
  issueKey: string,
  region: Locator
): Promise<void> {
  const answer = await response;
  expect(answer.status()).toBe(200);
  const body = (await answer.json()) as IssueCollaborators;
  const legionEntry = (role: LegionRole, replacedBy: string | null) => ({
    replaced_by: replacedBy,
    role,
    role_token: issueRoleToken(issueKey, role),
  });
  expect(body).toMatchObject({
    agents: [
      { legion: legionEntry("implementer", null), session_id: oldImplementer },
      { legion: legionEntry("tester", null), session_id: liveTester },
      { legion: legionEntry("reviewer", null), session_id: newReviewer },
      { legion: legionEntry("reviewer", newReviewer), session_id: oldReviewer },
    ],
    legion_registry: "ok",
  });
  const [, , newest, replaced] = body.agents ?? [];
  expect(replaced?.legion?.replaced_at).toBe(newest?.legion?.started_at);

  const legion = region.getByRole("region", { name: "Legion agents" });
  await expect(legion.getByRole("heading", { level: 3 })).toHaveText([
    "implementer",
    "tester",
    "reviewer",
  ]);
  const names = legion.locator("[data-collaborator] [data-agent-name]");
  await expect(names).toHaveCount(4);
  expect(
    await names.evaluateAll((nodes) => nodes.map((node) => node.getAttribute("data-agent-name")))
  ).toEqual([oldImplementer, liveTester, newReviewer, oldReviewer]);
  await expect(legion.locator(`[data-replaced-by="${newReviewer}"]`)).toHaveCount(1);
  await expect(
    region.getByText("Legion's record of this issue's agents could not be read.")
  ).toHaveCount(0);
}

export async function setLegionAnswering(answering: boolean): Promise<void> {
  await fixtureRequest("/__fixture/legion-answering", "PUT", { answering });
}

export async function getSentMessages(): Promise<Record<string, unknown>[]> {
  return (await fixtureRequest("/__fixture/sends", "GET")).json() as Promise<
    Record<string, unknown>[]
  >;
}

export async function getPublishedMessages(): Promise<Record<string, unknown>[]> {
  return (await fixtureRequest("/__fixture/publishes", "GET")).json() as Promise<
    Record<string, unknown>[]
  >;
}

export interface BusFrame {
  readonly subject: string;
  readonly session: string;
  readonly envelope: unknown;
}

export async function getBusFrames(session?: string): Promise<BusFrame[]> {
  const path = `/__fixture/bus-frames${session === undefined ? "" : `?session=${encodeURIComponent(session)}`}`;
  const response = await fetch(`http://127.0.0.1:${harnessPorts().fakeEnvoy.port}${path}`);
  if (response.status === 409) {
    throw new Error(
      `GET ${path} answered 409 ${await response.text()}: this row's stack started with no ` +
        "bus, so nothing the outbox sends can reach it. Run it in `chromium-bus` (`bun run " +
        "e2e:bus` in packages/dispatch), whose stack starts a JetStream server of its own " +
        "(e2e/harness-bus.ts)."
    );
  }
  if (!response.ok) {
    throw new Error(`GET ${path} failed: ${response.status} ${await response.text()}`);
  }
  return (await response.json()) as BusFrame[];
}

export interface BusEvent {
  readonly session: string;
  readonly envelopeEventId: unknown;
  readonly id: unknown;
  readonly type: unknown;
  readonly payload: Record<string, unknown> | undefined;
}

export async function getBusEvents(session?: string): Promise<BusEvent[]> {
  return (await getBusFrames(session)).map((frame) => {
    const envelope = (typeof frame.envelope === "object" ? frame.envelope : null) as Record<
      string,
      unknown
    > | null;
    const event =
      typeof envelope?.payload === "string"
        ? (JSON.parse(envelope.payload) as Record<string, unknown>)
        : undefined;
    return {
      envelopeEventId: envelope?.event_id,
      id: event?.id,
      payload: event?.payload as Record<string, unknown> | undefined,
      session: frame.session,
      type: event?.type,
    };
  });
}

export function isBroadcastInput(body: unknown): body is CreateBroadcastV2Input {
  return (
    typeof body === "object" &&
    body !== null &&
    "body" in body &&
    typeof body.body === "string" &&
    "delivery" in body &&
    DELIVERY_CAPABILITIES.some((mode) => mode === body.delivery) &&
    "session_ids" in body &&
    Array.isArray(body.session_ids) &&
    body.session_ids.every((id) => typeof id === "string")
  );
}

export function postedBroadcasts(page: Page): KeyedWrite<CreateBroadcastV2Input>[] {
  return watchWrites(page, "POST", "/api/v2/broadcasts", isBroadcastInput);
}

export function broadcastSends(page: Page): KeyedWrite<CreateBroadcastV2Input>[] {
  const sends: KeyedWrite<CreateBroadcastV2Input>[] = [];
  const owed = new Set<string | undefined>();
  const isBroadcastPost = (request: { method(): string; url(): string }) =>
    request.method() === "POST" && new URL(request.url()).pathname === "/api/v2/broadcasts";
  page.on("request", (request) => {
    if (!isBroadcastPost(request)) return;
    const send = keyedWrite(request, isBroadcastInput);
    if (!owed.delete(send.key)) sends.push(send);
  });
  page.on("response", async (response) => {
    if (!isBroadcastPost(response.request()) || !response.ok()) return;
    const created = (await response.json()) as BroadcastCreated;
    const pending = (created.recipients ?? []).some(
      ({ message: { deliveries } }) =>
        deliveries?.length === 1 && deliveries[0]?.state === "pending"
    );
    if (pending) owed.add(response.request().headers()["idempotency-key"]);
  });
  return sends;
}

export const BROADCAST_REFUSED = "no selected session can receive this message";

export const QUEUED = (name: string) =>
  `Queued: ${name} is stopped; it gets the message if it runs again within 72 hours`;

export async function refuseBroadcasts(page: Page): Promise<{ allow: () => void }> {
  let refusing = true;
  await page.route("**/api/v2/broadcasts", (route) =>
    refusing && route.request().method() === "POST"
      ? route.fulfill({
          body: JSON.stringify({ code: "BROADCAST_EMPTY", error: BROADCAST_REFUSED }),
          contentType: "application/json",
          status: 400,
        })
      : route.fallback()
  );
  return {
    allow: () => {
      refusing = false;
    },
  };
}

export interface FakeInterest {
  session_id: string;
  topics: string[];
  updated_at?: number;
  last_seen?: number;
}

export async function setInterests(rows: FakeInterest[]): Promise<void> {
  await fixtureRequest("/__fixture/interests", "PUT", rows);
}

export async function getUnsubscribeCalls(): Promise<{ session_id: string; topics: string[] }[]> {
  return (await fixtureRequest("/__fixture/unsubscribe-calls", "GET")).json() as Promise<
    { session_id: string; topics: string[] }[]
  >;
}

export const plannerSession: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/srv/planner",
  machine_id: "box-1",
  roles: ["planner"],
  session_id: sessionIds.planner,
  title: "Planner",
};
export const reviewerSession: FakeSession = {
  capabilities: ["aside", "btw"],
  dir: "/srv/reviewer",
  machine_id: "box-1",
  roles: ["reviewer"],
  session_id: sessionIds.reviewer,
  title: "Reviewer",
};

export const plannerMention = `[@${plannerSession.title}](dispatch://agent/${plannerSession.session_id})`;
export const reviewerMention = `[@${reviewerSession.title}](dispatch://agent/${reviewerSession.session_id})`;

export async function seedAgents(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Keyboard issue" });
  await createIssue({ project: "CORE", title: "Rollout plan" });
  await createAsk(
    issue.key,
    { question: "Which release?" },
    { actor: { id: plannerSession.session_id, kind: "session" }, as: "agent" }
  );
  await createComment(
    issue.key,
    { body: "Reviewing the diff." },
    { actor: { id: reviewerSession.session_id, kind: "session" }, as: "agent" }
  );
  await setLiveSessions([plannerSession, reviewerSession]);
  return issue.key;
}

export async function openAgents(page: Page): Promise<void> {
  await page.goto("/agents");
  await expect(page.getByRole("heading", { name: "Agents", level: 1 })).toBeVisible();
  await page.locator("body").focus();
}

export function shownAgentRows(page: Page): Locator {
  return page.locator("[data-agent-row]:not([hidden])");
}

export function agentRow(page: Page, sessionID: string): Locator {
  return page.locator(`[data-agent-row="${sessionID}"]`);
}

export function issueListOf(row: Locator): Locator {
  return row.locator("xpath=id(.//*[@data-agent-issue-picker]/@aria-controls)");
}

export function issueSearchIn(row: Locator): Locator {
  return issueListOf(row).getByRole("combobox", { name: "Issue" });
}

export function issueOption(row: Locator, key: string): Locator {
  return issueListOf(row).getByRole(
    "option",
    key === "" ? { exact: true, name: "No issue" } : { name: new RegExp(`^${key} `) }
  );
}

export function agentGroupToggle(page: Page, group: AgentGroup): Locator {
  return page.getByTestId(`agents-group-toggle-${group}`);
}

export async function toggleAgentGroup(page: Page, group: AgentGroup): Promise<void> {
  const toggle = agentGroupToggle(page, group);
  const fold = await expandedState(`the ${group} group's heading`, toggle);
  await clickExpandedControl(
    `the ${group} group's heading`,
    toggle,
    fold === "open" ? "shut" : "open"
  );
}

export async function openAgentFilters(page: Page): Promise<Locator> {
  return openFilterPanel(page);
}

export function agentFilter(page: Page, filter: "group" | "machine" | "role"): Locator {
  return page.getByRole("button", { name: `Filter by ${filter}` });
}

export async function openAgentFilter(
  page: Page,
  filter: "group" | "machine" | "role"
): Promise<void> {
  await openAgentFilters(page);
  const trigger = agentFilter(page, filter);
  await setExpanded(`the ${filter} filter`, trigger, "open");
}

export async function pickAgentFilter(
  page: Page,
  filter: "group" | "machine" | "role",
  option: string
): Promise<void> {
  await openAgentFilter(page, filter);
  await page.getByRole("option", { exact: true, name: option }).click();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("listbox")).toHaveCount(0);
  const panel = page.getByRole("dialog", { name: "Filter" });
  const panelTrigger = control(controlRow(page), CONTROL.panelTrigger);
  if ((await expandedState("the row's filter trigger", panelTrigger)) === "open") {
    await page.keyboard.press("Escape");
    await expect(panel).toHaveCount(0);
  }
}
