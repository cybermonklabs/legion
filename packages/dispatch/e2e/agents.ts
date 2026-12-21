import { DELIVERY_CAPABILITIES, type LegionRole, roleToken } from "@legion/contracts";
import {
  type BrowserContext,
  expect,
  type Locator,
  type Page,
  type Response as PlaywrightResponse,
} from "@playwright/test";

import type {
  BroadcastCreated,
  CreateBroadcastInput,
  IssueCollaborators,
  Message,
  TmuxPlace,
} from "../web/src/api/types";
import { CONTROL } from "../web/src/components/control-names";
import type { AgentGroup } from "../web/src/features/agents/agent-groups";
import { issueProject } from "../web/src/lib/issue-key";
import {
  answerAsk,
  claimIssue,
  createAgentMessage,
  createAsk,
  createComment,
  createIssue,
  createMessage,
  createProject,
  patchIssue,
  putIssueRoleHolders,
  replyToMessageDelivery,
  userHeaders,
} from "./api";
import { control, controlRow, openFilterPanel } from "./filters";
import { harnessPorts } from "./harness-ports";
import { type KeyedWrite, keyedWrite, watchWrites } from "./keyed-writes";
import { sql } from "./psql";
import { sqlLiteral } from "./seed";
import { sessionIds } from "./session-ids";
import { clickExpandedControl, expandedState, setExpanded } from "./settled";

export interface FakeSession {
  session_id: string;
  title: string;
  dir?: string;
  machine_id?: string;
  // The session's real machine; the real listener falls back to machine_id when the session's
  // plugin predates this field, which the fake Envoy's asSeen mirrors (fake-envoy.ts).
  host?: string;
  /** Where this session sits in tmux, which `GET /api/v1/agents` answers unchanged and the
   *  machine pages draw. Absent is a session in no pane, as it is on the wire. */
  tmux_place?: TmuxPlace;
  roles?: string[];
  capabilities?: string[];
  last_seen?: number;
  port?: number;
  topics?: string[];
}

/** A request to a fake Envoy, by default this process's own stack's. The harness
 *  (e2e/harness-start.ts) starts that listener for local and deployed runs, so fixture state
 *  reaches whichever Dispatch server the suite targets; `port` is for the one process that
 *  addresses every stack's rather than its own (e2e/global-setup.ts). */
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

/** Clears all mutable fake Envoy state between e2e rows. */
export async function resetFakeEnvoy(port?: number): Promise<void> {
  await fixtureRequest("/__fixture/reset", "PUT", undefined, port);
}

export async function setLiveSessions(rows: FakeSession[], port?: number): Promise<void> {
  await fixtureRequest("/__fixture/sessions", "PUT", rows, port);
}

/** A live session for the Agents page to list, seen 5 s ago. Its id is a UUID, which Dispatch's
 *  agent routes require. `last_seen` is taken when the row seeds, never at a module's scope,
 *  which a worker evaluates once and every later spec of that worker ages. */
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

/** A session on the machine `box-1`, in `/srv/<id>`, that takes asides and btws and holds no
 *  role; `fields` replaces any of those. With no `last_seen` the fake Envoy stamps each read's own
 *  time on it (`asSeen`, `fake-envoy.ts`), so it never ages. */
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

/** One unread reply of the session `sessionID` to the reader, which is what keeps a row for a
 *  session that has since left the registry. Answers the reply's time, which a read of it names
 *  (`putAgentState`'s `read_through`). */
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

/** How the fake listener answers a send to a seeded session until a reseed: `200` takes it. `404`
 *  is "no live session": Dispatch then publishes a targeted message on the session's agent
 *  subject itself and records the attempt queued (`listQueuedMessages`), and a mention fails.
 *  `503` is a listener behind its starting gate, and Dispatch records the attempt failed once its
 *  take-over window has passed. A row that reads a failed targeted message and its Retry stages
 *  `503`. */
export async function setSessionSendStatus(
  sessionID: string,
  status: 200 | 404 | 503
): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_status: status,
  });
}

/** Holds every send to the session `ms` before the fake Envoy answers it, as a listener slow to
 *  take it would; 0 answers at once again. Dispatch's listener client gives up on an answer at
 *  5 s, so a hold that is to end in a delivery stays under that. */
export async function setSessionSendDelay(sessionID: string, ms: number): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_delay_ms: ms,
  });
}

/** What the fake listener's session store holds for an id, the question its per-session route
 *  answers. Only `absent` is a session that has ended. */
export type SessionRecord = "present" | "absent" | "unreadable";

/** Takes a seeded session out of the listener's live list, or puts it back, without reseeding: a
 *  reseed clears every fixture send status with it. This is the refilling-cache state and
 *  nothing more - the list is the listener's in-memory cache, while its per-session route reads
 *  the session store through - so the session still resolves 200 there and is still delivered
 *  to. A row that needs a session to have genuinely ended uses `setSessionRecord(id, "absent")`.
 */
export async function setSessionLive(sessionID: string, live: boolean): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { live });
}

/** Says what the listener's session store holds for a seeded session: `present` is a record the
 *  per-session route answers 200 from, and answering it puts the id back in the live list as the
 *  real listener's read-through warms its cache; `absent` ends the session with no record at all,
 *  in the registry or the known-session store, which drops it from the live list and makes every
 *  answer about it - the per-session route, the list and a send - report no live session, so
 *  Dispatch queues a targeted message to it itself; `unreadable` is the store read that did not
 *  answer at all, a 503 the caller must retry rather than read as an ended session. */
export async function setSessionRecord(sessionID: string, record: SessionRecord): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { record });
}

/** Stops a seeded session, or starts it again. A stopped session is one the listener knows only
 *  by its known-session record: it holds no registry entry, so it is out of the live list, a
 *  registry read that does not ask for `stopped` in its `include=` list gets the 404, and a send
 *  to it is stored for it and answered `state: "stopped"` with `recipient_state: "gone"`, which
 *  Dispatch records as a queued attempt. */
export async function setSessionStopped(sessionID: string, stopped: boolean): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    stopped,
  });
}

/** What a send to this session answers its connection was, whatever a registry read of it shows:
 *  `stopped` without stopping it is the session whose registry entry was still in place when
 *  Dispatch resolved it and whose process had gone by the send, which the listener's probe finds
 *  and answers with `recipient_state` still that entry's own. */
export async function setSessionSendState(
  sessionID: string,
  sendState: "connected" | "stopped"
): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    send_state: sendState,
  });
}

/** The state the fake listener's record puts a seeded session in. `gone` is not one of them: a
 *  session the listener holds no record of at all is `setSessionRecord(id, "absent")`. */
export type SessionState = "live" | "unresponsive";

/** Puts a seeded session past the listener's live window, or back inside it, without reseeding.
 *  An `unresponsive` session is still listed, still holds its roles and claims and is still
 *  delivered to; every answer about it carries that state, and `GET /v1/sessions` and the
 *  per-session route answer for it only when the caller asks with `include=unresponsive`, as
 *  Dispatch's own listener client always does (dispatch://INFRA-392). Pair it with
 *  `setSessionLastSeen` wherever the row's age matters: Dispatch dates the silence by that
 *  heartbeat and adds its claim grace to it. */
export async function setSessionState(sessionID: string, state: SessionState): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", { state });
}

/** The heartbeat every answer reports for a seeded session, in epoch milliseconds, in place of
 *  the read's own time: what an unresponsive session's silence is dated from, and what Dispatch
 *  adds `ISSUE_CLAIM_UNRESPONSIVE_GRACE_MS` to for the moment its claim comes free. */
export async function setSessionLastSeen(sessionID: string, lastSeen: number): Promise<void> {
  await fixtureRequest(`/__fixture/sessions/${encodeURIComponent(sessionID)}`, "PATCH", {
    last_seen: lastSeen,
  });
}

/** How the fake listener answers its two list reads (`GET /v1/sessions`, `GET /v1/interests/`):
 *  `ok` from the fixture; `refilling` with the real listener's refilling answer (503,
 *  `Retry-After: 5`, code `refilling`), which Dispatch reports as `ENVOY_REFILLING`; `down` with a
 *  503 that carries no code, which Dispatch reports as `ENVOY_UNAVAILABLE`. Every other route
 *  answers as before, and a session reseed keeps the state; `resetFakeEnvoy` puts it back to
 *  `ok`. */
export type ListsState = "ok" | "refilling" | "down";

/** Sets the fake listener's list answer. `retryAfterSeconds` is the `Retry-After` a refilling
 *  answer carries, the real listener's 5 when it is left out: the page's two retries of a refused
 *  read each wait that long and up to as much again (`queryRetryDelay`,
 *  `web/src/api/query-client.ts`), so a row that waits through several refilling reads sets 1. */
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

/** Makes every page `context` opens from now on poll the agent list every `pollMs` in place of the
 *  shell's 15 s (`AGENT_REGISTRY_POLL_MS`, read through `agentRegistryPollMs` in
 *  `web/src/features/refs/agent-registry.ts`), so a row that waits for a change of the list to
 *  reach an open page waits one short poll. Set before the page loads, as the poller reads it.
 *  `Reflect.set` rather than the property itself: the `Window` field is declared in that web
 *  module, which the docs site's program, which reads this file for its screenshots, does not
 *  load. */
export async function pollAgentListEvery(context: BrowserContext, pollMs: number): Promise<void> {
  await context.addInitScript((ms) => {
    Reflect.set(window, "__dispatchAgentRegistryPollMs", ms);
  }, pollMs);
}

/** How far `spendPageTimeUntil` moves the page's clock at each jump: the longest wait the shared
 *  retry policy takes before it asks again for a read Dispatch refused as refilling - the
 *  listener's `Retry-After: 5`, which Dispatch passes on, and up to as much again
 *  (`queryRetryDelay`, `web/src/api/query-client.ts`) - so one jump fires whichever retry waits. */
const PAGE_TIME_STEP_MS = 10_000;

/** How long `spendPageTimeUntil` and `holdPageClockWhen` wait between two readings of the page,
 *  so a reading after the clock moved is taken once what that move started has drawn. */
const PAGE_READ_INTERVALS = [50, 50, 100, 200, 500];

/** How far ahead of the page's own reading of its clock `holdPageClockWhen` pauses it. `pauseAt`
 *  takes a time on the page's clock and refuses one the clock has already passed ("Cannot
 *  fast-forward to the past"), and the clock runs on between that reading and the call, so the
 *  pause is set a second ahead. */
const PAGE_HOLD_LEAD_MS = 1_000;

/**
 * Spends `ms` of the page's own time in one jump, then sets the page's date back to the wall
 * clock's: the timers the jump fired keep the time they were moved, and only `Date.now()` goes
 * back. The clock is the page's context's (`page.clock` is its `BrowserContext`'s), so every page
 * of that context moves with it; a row installs it before the context's first page loads.
 *
 * The date goes back because nothing but the page's timers moves with this clock. The server
 * sends each live socket a heartbeat every 15 s of real time, and the page replaces a socket that
 * has carried no frame for 45 s by its own date (`LIVE_SOCKET_SILENT_MS`, read by
 * `replaceIfSilent` in `web/src/api/live-socket.ts`): a date left ahead by a few jumps passes that
 * between two heartbeats, and the new socket sends every subscription again. And the fake
 * listener and a row's seeds date what they write by the wall clock, so the page reads a
 * `last_seen` against the time it was written in.
 */
export async function spendPageTime(page: Page, ms: number): Promise<void> {
  await page.clock.fastForward(ms);
  await page.clock.setSystemTime(Date.now());
}

/**
 * Spends the page's own time, one `PAGE_TIME_STEP_MS` jump at a time (`spendPageTime`), until
 * `ready` answers true: how a row waits for a view to say the agent list is refilling, or to stop
 * saying so, without waiting out the page's timers on the wall clock. A view says so only once
 * the retry policy's two retries of the refused read are out, and each retry waits on a page
 * timer armed when the refusal before it comes back over the real network, so no single jump
 * fires both: a jump fires the retry whose refusal is in, and the pause between two jumps lets
 * the next refusal come back. A page that polls the agent list every 15 s
 * (`AGENT_REGISTRY_POLL_MS`) polls as the jumps pass its interval. `message` names what is waited
 * for, for a failure to say.
 */
export async function spendPageTimeUntil(
  page: Page,
  ready: () => Promise<boolean>,
  message: string
): Promise<void> {
  await expect
    .poll(
      async () => {
        // The page is read before the clock moves, a poll interval after the last jump, so what
        // that jump started has drawn: a poll it fired sends a read that has not answered yet
        // back to loading, and a reading taken straight after the jump could still show the
        // refusal the page has just let go of.
        if (await ready()) return true;
        await spendPageTime(page, PAGE_TIME_STEP_MS);
        return false;
      },
      { intervals: PAGE_READ_INTERVALS, message }
    )
    .toBe(true);
}

/**
 * Spends the page's own time as `spendPageTimeUntil` does until `ready` answers true, then holds
 * the page's clock still there: no page timer fires until the row calls `page.clock.resume()`, so
 * what the view says stays on the page while the row asserts it. A row asserts here what a view
 * says, and what it does not say, while a read stands refused. A read that holds no data goes
 * back to loading each time a poll sends it again, until its retries are refused again, and the
 * view says nothing of the refusal in that time. An assertion that something is absent retries
 * for the whole expect timeout, so on a running clock it can pass in such a window, whatever the
 * view says while the refusal stands.
 *
 * The pause moves the clock `PAGE_HOLD_LEAD_MS` ahead and fires every page timer that falls due
 * in that time, and a poll among them sends the read back to loading. So the page is read again a
 * poll interval after the pause, once what the pause fired has drawn, and if `ready` no longer
 * answers true the clock runs again and the time is spent until it does.
 */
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

/** The role token Dispatch's collaborators view names `role` of `issue` by: the token the Legion
 *  daemon names its claim of that role by, under a Legion project token that is the issue's
 *  Dispatch project lower-cased, the daemon's project being a Dispatch project key
 *  (`legionRoleTokenOf`, packages/envoy/internal/dispatch/api/issue_role_holders.go). A spec that
 *  gives a live session one of the issue's roles builds its token here, so the token the listener
 *  lists the session under is the one the view records the role by. */
export function issueRoleToken(issue: string, role: LegionRole): string {
  return roleToken(issueProject(issue).toLowerCase(), issue, role);
}

// The four Legion sessions of a closed issue's role-holder history (`publishRoleHolderHistory`),
// which the Collaborators tab and Details' people rows both list: a stopped implementer, one live
// tester, and two reviewer sessions of one role token, the new one replacing the old.
export const liveTester = "e2e-live-tester";
export const oldReviewer = "e2e-old-reviewer";
export const newReviewer = "e2e-new-reviewer";
export const oldImplementer = "e2e-old-implementer";

type CollaboratorSession =
  | typeof oldImplementer
  | typeof liveTester
  | typeof oldReviewer
  | typeof newReviewer;
type CollaboratorIdentity =
  | `person:${"alice" | "bob" | "carol" | "dave"}`
  | `session:${CollaboratorSession}`;

/** The bearer options a Legion session of the issue writes with, under the title the daemon
 *  names it by. Dispatch names a session by the newest title it stamped on a write
 *  (`delivery.ResolveSessionTitles`), which is how a session the listener has lost keeps its name. */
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

/** The Legion daemon's publications of `issueKey`'s role holders as its claims changed, each the
 *  issue's whole set: the implementer; the tester once the implementer's claim ended; the old
 *  reviewer beside the tester; the new reviewer in the old one's place. Each session that stops
 *  writes once while it holds its role (`asLegionSession`), which stamps the title it is named by
 *  once the listener has lost it. */
export async function publishRoleHolderHistory(
  issueKey: string,
  omittedSession?: string
): Promise<void> {
  const publish = (holders: Parameters<typeof putIssueRoleHolders>[1]) =>
    putIssueRoleHolders(
      issueKey,
      holders.filter(({ session }) => session !== omittedSession)
    );
  const comment = async (session: string, role: LegionRole, body: string) => {
    if (session !== omittedSession) {
      await createComment(issueKey, { body }, asLegionSession(session, role, issueKey));
    }
  };

  await publish([{ role: "implementer", session: oldImplementer }]);
  await comment(oldImplementer, "implementer", "The fix is in.");
  await publish([{ role: "tester", session: liveTester }]);
  await publish([
    { role: "tester", session: liveTester },
    { role: "reviewer", session: oldReviewer },
  ]);
  await comment(oldReviewer, "reviewer", "A first review.");
  await publish([
    { role: "tester", session: liveTester },
    { role: "reviewer", session: newReviewer },
  ]);
  await comment(newReviewer, "reviewer", "A second review.");
}

export interface CollaboratorsFixture {
  readonly issueKey: string;
  readonly tokens: Readonly<Record<"implementer" | "reviewer" | "tester", string>>;
}

/** Seeds the shared collaborators fixture: a closed issue assigned to alice, which bob commented
 *  on and messaged before the close, and the Legion agents its role holders name as the Legion
 *  daemon published them while it worked the issue (`publishRoleHolderHistory`): a stopped
 *  implementer, one live tester, and two reviewer sessions of one role token, the new one
 *  replacing the old. Dispatch builds the Legion agents from those publications alone
 *  (`issueCollaboratorsOf`, packages/envoy/internal/dispatch/api/issue_collaborators.go) — every
 *  pair a publication named, in the stored set or in a change's (`issue.role_holders_changed`),
 *  each started when Dispatch first recorded it, so the implementer the last set leaves out is
 *  listed too — and each role token from the issue's key, so the live tester's token is the one
 *  the listener lists it under (`issueRoleToken`). Membership rows also seed Carol's claim and
 *  a Legion daemon ask that Dave answers. The daemon is not a collaborator, so Bob's posting can
 *  be omitted without changing the ask. Other callers retain the original conversation. */
export async function seedCollaboratorsFixture(
  membership?: "complete" | { omit: CollaboratorIdentity }
): Promise<CollaboratorsFixture> {
  const omit = typeof membership === "object" ? membership.omit : undefined;
  await createProject({ key: "E2E", name: "Collaborators" });
  const issue = await createIssue({
    project: "E2E",
    spec: "The quick brown fox jumps over the lazy dog.",
    title: "Asked after it closed",
    ...(omit === "person:alice" ? { unassigned: true } : {}),
  });
  const issueKey = issue.key;
  if (omit !== "person:alice") {
    await patchIssue(issueKey, { assignee: "alice" });
  }
  if (omit !== "person:bob") {
    await createComment(issueKey, { body: "Bob was here before the close" }, { login: "bob" });
    await createMessage(issueKey, { body: "Bob's question" }, { login: "bob" });
  }

  if (membership !== undefined) {
    if (omit !== "person:carol") {
      await claimIssue(issueKey, { login: "carol" });
    }
    await userHeaders("dave");
    const ask = await createAsk(
      issueKey,
      { asked_of: "dave", question: "Is the release ready?" },
      { actor: { id: `legion-daemon:${issueProject(issueKey)}`, kind: "session" }, as: "agent" }
    );
    if (omit !== "person:dave") {
      await answerAsk(
        ask.id,
        { expected_edited_at: null, text: "Yes, the release is ready." },
        { login: "dave" }
      );
    }
  }

  // Omit both the holder records and the title-stamping posts for a missing Legion identity.
  const omittedSession = omit?.startsWith("session:") ? omit.slice("session:".length) : undefined;
  await publishRoleHolderHistory(issueKey, omittedSession);
  await patchIssue(issueKey, { status: "done" }, { login: "bob" });

  // Keep the listener fixture unchanged: it must not add an unrecorded session to the tab.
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

export const a11OtherIssueAgent = "e2e-recorded-other-issue";
export const a11UnrecordedAgent = "e2e-unrecorded-same-issue";

export async function seedA11ExcludedCollaborators() {
  const { issueKey, tokens } = await seedCollaboratorsFixture("complete");
  const other = await createIssue({
    project: issueProject(issueKey),
    title: "A different issue in the same project",
  });
  await putIssueRoleHolders(other.key, [{ role: "tester", session: a11OtherIssueAgent }]);
  await createComment(
    other.key,
    { body: "I worked on this issue only." },
    asLegionSession(a11OtherIssueAgent, "tester", other.key)
  );
  await setLiveSessions([
    { session_id: liveTester, roles: [tokens.tester] },
    { session_id: a11OtherIssueAgent, roles: [issueRoleToken(other.key, "tester")] },
    { session_id: a11UnrecordedAgent, roles: [tokens.tester] },
  ]);
  return { issueKey, otherIssueKey: other.key };
}

/** A publication normally puts the same pairs into the current set and both sides of nearby
 *  events. Seed the two real stores independently so every read source has an exclusive witness.
 *  The same tester also occurs in every source, including under another historical role.
 */
export async function seedCollaboratorHolderSources(
  omit?: "current" | "holders" | "previous_holders"
): Promise<string> {
  await createProject({ key: "E2E", name: "Collaborator holder sources" });
  const { key } = await createIssue({
    assignee: "alice",
    project: "E2E",
    title: "One collaborator from each holder source",
  });
  const issue = sqlLiteral(key);
  const shared = "e2e-holder-in-all-sources";
  const now = new Date();
  const recordedAt = now.toISOString();
  const previousAt = new Date(now.getTime() - 1_000).toISOString();
  const payload = sqlLiteral(
    JSON.stringify({
      holders:
        omit === "holders"
          ? []
          : [
              { recorded_at: recordedAt, role: "reviewer", session: "e2e-event-holder-only" },
              { recorded_at: recordedAt, role: "architect", session: shared },
            ],
      key,
      previous_holders:
        omit === "previous_holders"
          ? []
          : [
              { recorded_at: previousAt, role: "reviewer", session: "e2e-previous-holder-only" },
              { recorded_at: previousAt, role: "tester", session: shared },
            ],
    })
  );
  await sql(
    "begin",
    `with bumped as (
       update issues set last_seq = last_seq + 1, last_event_at = now() where key = ${issue}
       returning last_seq
     )
     insert into events (issue_key, seq, type, actor, payload, notify, published_at)
     select ${issue}, last_seq, 'issue.role_holders_changed',
       '{"kind":"session","id":"legion-daemon:E2E"}'::jsonb, ${payload}::jsonb, false, now()
     from bumped`,
    ...(omit === "current"
      ? []
      : [
          `insert into issue_role_session_holders (issue_key, role, session, recorded_at)
           values
             (${issue}, 'implementer', 'e2e-current-holder-only', ${sqlLiteral(recordedAt)}),
             (${issue}, 'tester', ${sqlLiteral(shared)}, ${sqlLiteral(previousAt)})`,
        ]),
    "commit"
  );
  return key;
}

/** The selector for an agent's own row name in the collaborators list: the name `Row` marks
 *  `data-collaborator` (`CollaboratorsTab.tsx`, `IssueCollaboratorList.tsx`), never one that
 *  names it as another row's replacement. */
export function collaboratorRowNameSelector(sessionId: string): string {
  return `[data-collaborator] [data-agent-name="${sessionId}"]`;
}

/** Asserts that `response` (the page's `GET /api/v1/issues/<key>/collaborators` read while the
 *  Envoy listener is unreachable) and `region` (the Collaborators tab panel or Details'
 *  collaborators panel) carry the shared fixture's four Legion agents in workflow order and each
 *  role's newest first, with `legion_registry: "ok"`, `replaced_at` equal to the newest reviewer's
 *  `started_at`, one `data-replaced-by` the new reviewer, and no notice that Legion's record could
 *  not be read. */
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

/** Sets the answering flag every Legion project of the fake listener last stated: whether a
 *  daemon answers for the project's stopped agents. While it is set, the listener's role lookup
 *  answers its 404 for a Legion role token no live session holds with `answering: true`, so
 *  Dispatch publishes a message for that role, which the listener keeps for the role's first
 *  holder. It is false until set; a session reseed keeps it, and `resetFakeEnvoy` puts it back. */
export async function setLegionAnswering(answering: boolean): Promise<void> {
  await fixtureRequest("/__fixture/legion-answering", "PUT", { answering });
}

export async function getSentMessages(): Promise<Record<string, unknown>[]> {
  return (await fixtureRequest("/__fixture/sends", "GET")).json() as Promise<
    Record<string, unknown>[]
  >;
}

/** Every publish the fake listener's publish route took, in order: a role's topic, the send's own
 *  fields and `keep`, as Dispatch writes one for a role it keeps a message for. */
export async function getPublishedMessages(): Promise<Record<string, unknown>[]> {
  return (await fixtureRequest("/__fixture/publishes", "GET")).json() as Promise<
    Record<string, unknown>[]
  >;
}

/** One message the outbox published on a session's agent subject, as the fake listener read it
 *  off its stack's bus (`GET /__fixture/bus-frames`, e2e/fake-envoy.ts): the subject, the session
 *  it names and the envelope it carried. */
export interface BusFrame {
  readonly subject: string;
  readonly session: string;
  readonly envelope: unknown;
}

/** The frames the fake listener read off its stack's bus since its last reset, oldest first, for
 *  `session` alone when one is named. A stack started with no bus has none to read, and the fake
 *  answers 409: this throws on it, naming the project that runs a bus, so a bus row on such a
 *  stack fails rather than reading the absence of every frame as nothing sent. */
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

/** A frame read as the Dispatch event it carries: the envelope's own `event_id`, and the event its
 *  `payload` holds, which the outbox writes as that event's JSON in a string (`envelope`,
 *  packages/envoy/internal/dispatch/outbox/publisher.go) - its id, its type and its payload. A
 *  frame that carries no event reads with none of them. */
export interface BusEvent {
  readonly session: string;
  /** The envelope's `event_id`, `dispatch-<id>` of the event it carries. */
  readonly envelopeEventId: unknown;
  readonly id: unknown;
  readonly type: unknown;
  readonly payload: Record<string, unknown> | undefined;
}

/** `getBusFrames`, each frame read as the event it carries (`BusEvent`). */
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

/** Whether a body the page posted is a broadcast's input. */
export function isBroadcastInput(body: unknown): body is CreateBroadcastInput {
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

/** Every broadcast request the page posts from here on, in order, as the body it sent and the
 *  `Idempotency-Key` it sent it under - a route that fulfils a request itself still lists it. */
export function postedBroadcasts(page: Page): KeyedWrite<CreateBroadcastInput>[] {
  return watchWrites(page, "POST", "/api/v1/broadcasts", isBroadcastInput);
}

/** Every broadcast the page sends from here on, in order: each press, Retry and Restore draft, as
 *  the body and key it sent. A repeat is not a send of its own: Dispatch answers a broadcast
 *  before it delivers, and while that answer still shows a recipient whose one attempt is pending,
 *  the page asks again under the same key (`broadcast-queue.ts`), so the POSTs of one send
 *  outnumber it. A POST under the key of an answer that left a recipient pending is that repeat,
 *  and is not listed; `postedBroadcasts` lists every POST. */
export function broadcastSends(page: Page): KeyedWrite<CreateBroadcastInput>[] {
  const sends: KeyedWrite<CreateBroadcastInput>[] = [];
  const owed = new Set<string | undefined>();
  const isBroadcastPost = (request: { method(): string; url(): string }) =>
    request.method() === "POST" && new URL(request.url()).pathname === "/api/v1/broadcasts";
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

/** The reason `refuseBroadcasts` gives, which a refused row shows after `Could not send to N
 *  agents: `. */
export const BROADCAST_REFUSED = "no selected session can receive this message";

/** The sentence a person reads for an attempt Dispatch records `queued`, for a session named
 *  `name`: the listener stored the message, or Dispatch queued it on the session's agent subject
 *  itself. It is spelt out here rather than imported from the SPA, so a change to the SPA's
 *  wording fails the rows that read it rather than passing with it. */
export const QUEUED = (name: string) =>
  `Queued: ${name} is stopped; it gets the message if it runs again within 72 hours`;

/** Refuses every broadcast POST as Dispatch does one no selected session can receive (400
 *  `BROADCAST_EMPTY`), until `allow()`. A broadcast tries a failed fetch, a 5xx or a 429 again
 *  under its key until Dispatch answers, so a refusal is a 4xx of Dispatch's own. The selected
 *  sessions stay live, so the page's 15 s agent poll cannot empty the list mid-row. */
export async function refuseBroadcasts(page: Page): Promise<{ allow: () => void }> {
  let refusing = true;
  await page.route("**/api/v1/broadcasts", (route) =>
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

/** A persisted interest row to seed, served by the fake listener as given. `updated_at` is the
 *  row's own last write; `last_seen` is the session's last heartbeat as the listener still knows
 *  it, absent when the listener has lost it. */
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

// The Agents page's keyboard rows, in `keyboard-agents.e2e.ts`, `keyboard-palette.e2e.ts` and the
// picker spec the WebKit and Firefox projects also run, share one page: two live sessions, each
// with Dispatch activity of its own, so both sit under `Active` rather than under `Idle` or
// `Quiet`.
// The Planner's open ask waits on the viewer, which puts it under `Needs you`, above the
// Reviewer. Neither carries a `last_seen`: the fake Envoy answers every read of a session seeded
// without one with the current time, so a shared seed never ages into `Quiet`. A time computed
// here would: this module is evaluated once per Playwright worker, at the first spec that
// imports it, and the time would age with every spec the worker runs after that, until the
// sessions fell under `Quiet`.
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

/** What a pick of one of those two sessions writes into a draft, and what a channel of its own
 *  seeds there: the mention that names the party (`partyLink`), which is the
 *  whole record of who the write addresses. */
export const plannerMention = `[@${plannerSession.title}](dispatch://agent/${plannerSession.session_id})`;
export const reviewerMention = `[@${reviewerSession.title}](dispatch://agent/${reviewerSession.session_id})`;

/** Both sessions live, both with Dispatch activity, and two open issues for the picker to offer:
 *  a keyboard reader has to be able to pass the first to reach the second. Returns the first. */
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

/** The keymap binds only once sign-in resolves (`AuthGate` renders a skeleton until
 *  `/auth/whoami` answers), so a key pressed before the page renders reaches no handler. */
export async function openAgents(page: Page): Promise<void> {
  await page.goto("/agents");
  await expect(page.getByRole("heading", { name: "Agents", level: 1 })).toBeVisible();
  await page.locator("body").focus();
}

/** The rows a reader sees: the ones the window drew, less any it keeps mounted and hidden. The
 *  list is windowed, so this counts what is on the page and never what the filters match - that
 *  is each group heading's own count - and a long list draws only part of itself. Counting,
 *  indexing or ordering the page's rows goes through this. */
export function shownAgentRows(page: Page): Locator {
  return page.locator("[data-agent-row]:not([hidden])");
}

/** One session's row, wherever the window has it: drawn, or mounted and hidden because the
 *  reader opened it and a fold or a filter now hides it. A row nobody has opened that the window
 *  has not drawn is in no part of the page, so an assertion says which it expects
 *  (`toBeVisible`, `toBeHidden` with `toHaveCount(1)`, or `toHaveCount(0)`). */
export function agentRow(page: Page, sessionID: string): Locator {
  return page.locator(`[data-agent-row="${sessionID}"]`);
}

/** The Issue list a row's own trigger - its `Choose issue` toggle - opened. The list is portalled
 *  out of the row, so it is found through the panel that trigger names in `aria-controls`: this
 *  row's list and no other list of the page. While the list is shut the trigger names nothing,
 *  and this finds nothing. */
export function issueListOf(row: Locator): Locator {
  return row.locator("xpath=id(.//*[@data-agent-issue-picker]/@aria-controls)");
}

/** The text box of a row's open Issue list, which narrows its issues and takes the arrows and
 *  Enter: found through `issueListOf`, so while the list is shut this finds nothing. */
export function issueSearchIn(row: Locator): Locator {
  return issueListOf(row).getByRole("combobox", { name: "Issue" });
}

/** The option of a row's open Issue list that picks `key`: an issue's key (its row reads
 *  `CORE-1 · <title>`, or `CORE-1 (closed)`), or `""` for `No issue`. */
export function issueOption(row: Locator, key: string): Locator {
  return issueListOf(row).getByRole(
    "option",
    key === "" ? { exact: true, name: "No issue" } : { name: new RegExp(`^${key} `) }
  );
}

/** One of the page's four group headings (INFRA-812, R7), whose accessible name is the group's
 *  name and its count: `Idle (3)`, or `Idle (3, 1 selected)` once a row of it is selected. */
export function agentGroupToggle(page: Page, group: AgentGroup): Locator {
  return page.getByTestId(`agents-group-toggle-${group}`);
}

/** Collapses `group` if it is open, or opens it if it is closed: every group is open when the
 *  page loads, so a row that needs one shut says so. The heading says which it is, and is read
 *  once the page has drawn it rather than at the instant it attaches. */
export async function toggleAgentGroup(page: Page, group: AgentGroup): Promise<void> {
  const toggle = agentGroupToggle(page, group);
  const fold = await expandedState(`the ${group} group's heading`, toggle);
  await clickExpandedControl(
    `the ${group} group's heading`,
    toggle,
    fold === "open" ? "shut" : "open"
  );
}

/** The three filters live in the panel the row's one **Filter** trigger opens: opens it unless
 *  it is open already, and hands the panel back. */
export async function openAgentFilters(page: Page): Promise<Locator> {
  return openFilterPanel(page);
}

/** The group, machine or role filter's trigger, inside that panel. Each of the three is a
 *  `MultiSelect` (R7), named by what it filters rather than by what is ticked in it; absent
 *  until the panel is open. */
export function agentFilter(page: Page, filter: "group" | "machine" | "role"): Locator {
  return page.getByRole("button", { name: `Filter by ${filter}` });
}

/** Opens a filter's panel if it is shut, once the panel the three stand in is open. Its trigger's
 *  `aria-expanded` says which it is, and is read once the page has drawn the trigger rather than
 *  at the instant it attaches. */
export async function openAgentFilter(
  page: Page,
  filter: "group" | "machine" | "role"
): Promise<void> {
  await openAgentFilters(page);
  const trigger = agentFilter(page, filter);
  await setExpanded(`the ${filter} filter`, trigger, "open");
}

/** Ticks or unticks one option of a filter and closes its popover, and the panel the three
 *  stand in with it, so neither portalled layer covers the control the row drives next. */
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
