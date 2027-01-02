import { beforeEach, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { existsSync, readFileSync } from "node:fs";
import * as path from "node:path";
import { restartRowGuard, runnerFrom } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { SQL } from "bun";
import { z } from "zod";
import type { Block, Cleanup } from "../../../../pi-shared/test/omp-harness";
import {
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../../test/dispatch-cli-live";
import {
  type DispatchProcess,
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
  useDispatchServerBuild,
  useDispatchStackDirectory,
} from "../../../test/dispatch-stack";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "../../../test/envoy-stack";
import {
  bringsAsOwnTurn,
  builtPiEnvoy,
  type ClaudeSession,
  captureFrames,
  DISPATCH_MODEL_LABEL,
  dispatchCommandBin,
  type FrameCapture,
  framesOf,
  type HostBroker,
  isMessageRoute,
  type ListenerIdentity,
  listenerGet,
  type ModelTurn,
  newInputText,
  type OmpSession,
  ownPluginCopy,
  type RecordedRequest,
  type RecordingProxy,
  type RelayFrameHold,
  readsOutsideLists,
  type SessionStack,
  type StubModel,
  shellStep,
  startClaudeSession,
  startHostBroker,
  startListenerIdentity,
  startOmpSession,
  startRecordingProxy,
  startRelayFrameHold,
  startStubModel,
  watchAgentStream,
} from "../../../test/release-one-stack";

export const {
  LEGION_TEST_OMP,
  LEGION_TEST_CLAUDE,
  LEGION_TEST_CODEX,
  DISPATCH_BASE_BINARY,
  DISPATCH_RELEASE_ONE_WEB_DIST,
  TEST_TMPDIR,
  PATH: SHELL_PATH = "",
} = process.env;
export const PERSON = "alice";
export const PROJECT = "STACK";
export const DESK = "session-release-one-desk";
export const BROWSER_ROW =
  "c-direct-post: a person's Send from the Agents page reaches the stack's session";
export const answerOf = (label: string): string => `The stand-in answered for ${label}.`;
export const ASK_QUESTION = "Should the canary roll back before the merge freeze?";
export const ASK_OPTIONS = [{ label: "Roll back" }, { label: "Keep it" }];
export const DEFINED_WORD = "canary";
export const BASE_ANSWER_LIMIT_MS = 30_000;
export const BASE_FIRST_ROW_BUDGET_MS = 25_000;
export const ANSWERS_ROUTE = /^\/api\/v[12]\/agents\/[^/]+\/answers$/;
export const STOPPED: readonly Block[] = [{ type: "text", text: "Stopped." }];
export const CreatedPost = z.object({ id: z.string() });
export const StopAnswer = z.object({
  outcome: z.string(),
  withdrawn: z.array(z.string()).optional(),
});
export const stackEnabled = dispatchStackEnabled && envoyStackEnabled;

export interface Gate<T> {
  readonly promise: Promise<T>;
  resolve(value: T): void;
}
export interface Attempt {
  readonly target: string;
  readonly attempt: number;
  readonly delivery: string;
  readonly state: string;
  readonly session_id: string | null;
  readonly envelope_id: string | null;
  readonly error: string | null;
  readonly reply_id: string | null;
  readonly accepted_at: string | null;
  readonly withdrawn_at: string | null;
  readonly urgency: string | null;
  readonly connected_only: string | null;
  readonly command_outcome: string | null;
  readonly write_receipt: string | null;
}
export interface Post {
  readonly id: string;
  readonly body: string;
  readonly author: { readonly kind: string; readonly id: string };
  readonly issue_key: string | null;
  readonly artifact_id: string | null;
  readonly direct_session_id: string | null;
  readonly reply_to: string | null;
  readonly deleted_at: string | null;
}

export function running<T>(value: T | undefined, what: string): T {
  if (value === undefined) throw new Error(`${what} did not start`);
  return value;
}

interface LaneSetup {
  readonly omp?: readonly string[];
  readonly claude?: readonly string[];
  readonly ompRows?: boolean;
  readonly claudeRows?: boolean;
  readonly baseFirst?: boolean;
  readonly frames?: boolean;
  readonly listenerProxy?: boolean;
  readonly frameHold?: boolean;
  readonly rewriteDefine?: boolean;
  readonly issue?: boolean;
  readonly claimant?: string;
  readonly reviewer?: string;
  readonly baseProcess?: boolean;
  readonly olderPlugins?: boolean;
}

const LANES = {
  mentions: { omp: ["A", "B"], frames: true, issue: true, claimant: "B" },
  "mentions-reviewer": { omp: ["B", "C"], frames: true, issue: true, reviewer: "C" },
  "mentions-frames": {
    omp: ["T", "C"],
    frames: true,
    issue: true,
    reviewer: "C",
    rewriteDefine: true,
  },
  direct: { claudeRows: true, frames: true },
  "direct-takes": { omp: ["S"], frames: true, listenerProxy: true, issue: true },
  "direct-lists": { omp: ["S"], frames: true, issue: true },
  "direct-holds": { omp: ["S"], frames: true, issue: true },
  "direct-acts": { omp: ["S", "T"], frames: true },
  "message-acts": { omp: ["T"], frames: true, issue: true },
  claude: { claude: ["S2"], issue: true, baseProcess: true, frameHold: true },
  "answer-not-stored-omp": { ompRows: true, baseProcess: true },
  "answer-not-stored-claude": { claudeRows: true, baseProcess: true },
  "answer-not-stored-codex-btw": { baseProcess: true },
  "answer-not-stored-codex-typed": { baseProcess: true },
  browser: { omp: ["S"] },
  "base-first": { baseFirst: true, claudeRows: true },
  "base-first-rollout": { baseFirst: true, ompRows: true, frames: true },
  "base-first-rollout-moved": { baseFirst: true, ompRows: true, frames: true },
  "older-plugins": { omp: ["O"], claude: ["K"], olderPlugins: true },
  "delivery-id": { omp: ["F"], listenerProxy: true, issue: true },
} satisfies Record<string, LaneSetup>;

type Lane = keyof typeof LANES;
type PersonRequest = <T>(method: string, route: string, body?: unknown) => Promise<T>;
const AnswerItem = z.object({ id: z.string(), kind: z.string(), targeted: z.boolean().optional() });
type AnswerItem = z.infer<typeof AnswerItem>;

interface Rollout {
  readonly base: DispatchStack;
  readonly release1Process: DispatchProcess;
  readonly release1: PersonRequest;
  readonly atBase: PersonRequest;
  readonly issue: string;
  readonly proxy: RecordingProxy;
  readonly s5: OmpSession;
}

const LANE_ATTEMPT_MS = 45_000;
const LANE_STOP_MS = 3_000;
const ROW_BUDGET_MS = 4_000;
const BUN_TIMEOUT_MARGIN_MS = 2_000;
const TRAIL_REQUESTS = 4;
const TRAIL_CHARACTERS = 600;

function deadlineEnd(): number {
  const end = Number(process.env["LEGION_DEADLINE_END"]);
  return end > 0 ? end * 1_000 - performance.timeOrigin : LANE_ATTEMPT_MS;
}

const laneEnd = (): number => deadlineEnd() - LANE_STOP_MS;

function guardFor(ms: number): number {
  const span = Math.max(0, ms);
  return Math.ceil(span <= 19_000 ? span + 1_000 : (span * 20) / 19);
}

function rowPattern(args: readonly string[]): RegExp | undefined {
  const at = args.findIndex((arg) => arg === "-t" || arg === "--test-name-pattern");
  const named =
    at === -1
      ? args
          .find((arg) => arg.startsWith("--test-name-pattern="))
          ?.slice("--test-name-pattern=".length)
      : args[at + 1];
  return named === undefined ? undefined : new RegExp(named);
}

function longestSpan(args: readonly string[]): number {
  const { guardMs } = runnerFrom(args, undefined);
  return guardMs === 0 ? Number.POSITIVE_INFINITY : guardMs - BUN_TIMEOUT_MARGIN_MS;
}

async function together(starts: readonly (() => Promise<void>)[]): Promise<void> {
  const ended = await Promise.allSettled(starts.map((start) => start()));
  const failed = ended.find((each): each is PromiseRejectedResult => each.status === "rejected");
  if (failed !== undefined) throw failed.reason;
}

export function createStackHarness(lane: Lane) {
  const setup: LaneSetup = LANES[lane];
  const directories = useDispatchCliDirectories();
  const envoyDirectory = useEnvoyStackDirectory();
  const baseDirectory = useDispatchStackDirectory();
  const rolloutDirectory = useDispatchStackDirectory();
  const scratch = temporaryDirectory(`release-one-stack-${lane}`);
  const dispatchServer = useDispatchServerBuild();
  const cleanup: Cleanup = [];
  let hostBroker: HostBroker | undefined;
  let identity: ListenerIdentity | undefined;
  let envoy: EnvoyStack | undefined;
  let stack: DispatchStack | undefined;
  let proxy: RecordingProxy | undefined;
  let envoyProxy: RecordingProxy | undefined;
  let natsProxy: RelayFrameHold | undefined;
  let model: StubModel | undefined;
  let frames: FrameCapture | undefined;
  let sessionStack: SessionStack | undefined;
  let plugin = "";
  let piEnvoy = "";
  let issue = "";
  let role = "";
  const heldSends = new Map<string, Gate<void>>();
  const waitingSends = new Set<string>();
  const heldFrames = new Set<string>();
  const omp = new Map<string, OmpSession>();
  const claude = new Map<string, ClaudeSession>();
  const rows: { readonly title: string; readonly budget: number }[] = [];
  let rowsBegun = 0;
  let shareEnd = 0;
  const args = existsSync("/proc/self/cmdline")
    ? readFileSync("/proc/self/cmdline", "utf8").split("\0")
    : process.argv;
  const pattern = rowPattern(args);
  const longest = longestSpan(args);
  function selectedRows(): typeof rows {
    const selected = rows.filter((each) => pattern?.test(each.title) ?? true);
    return selected.length > 0 ? selected : rows;
  }
  beforeEach(() => {
    const ahead = selectedRows().slice(rowsBegun);
    rowsBegun += 1;
    const budget = ahead[0]?.budget ?? ROW_BUDGET_MS;
    const owed = ahead.reduce((sum, each) => sum + each.budget, 0);
    const now = performance.now();
    shareEnd = now + Math.min(longest, ((laneEnd() - now) * budget) / Math.max(budget, owed));
    restartRowGuard(guardFor(shareEnd - now));
  });
  function row(title: string, body: () => Promise<void>, budget = ROW_BUDGET_MS): void {
    rows.push({ title, budget });
    test(title, body);
  }
  function limitRow(ms: number): number {
    const span = Math.max(0, Math.min(ms, shareEnd - performance.now()));
    restartRowGuard(guardFor(span));
    return Math.round(span);
  }
  const live = dispatchCliLive({
    stack: () => stack,
    session: DESK,
    person: PERSON,
    identity: "cookie-dev-signin",
    cliUrl: () => running(proxy, "the recording proxy").url,
    spec: "# Design\n\nThe design, as it stands.\n",
    directories,
  });

  const session = (label: string): OmpSession =>
    running(omp.get(label), `Oh My Pi session ${label}`);
  const database = <T>(read: (db: SQL) => Promise<T>): Promise<T> =>
    running(stack, "the Dispatch stack").readDatabase(read);
  const attemptsOf = async (post: string): Promise<Attempt[]> =>
    (
      await database(
        (db) => db<{ row: Attempt }[]>`
      select to_jsonb(d) as row from comment_deliveries d
      where comment_id = ${post} order by target, attempt`
      )
    ).map(({ row }) => row);
  const postOf = async (id: string): Promise<Post | undefined> =>
    (
      await database(
        (db) => db<{ row: Post }[]>`
      select to_jsonb(c) as row from comments c where id = ${id}`
      )
    )[0]?.row;
  const repliesTo = async (id: string): Promise<Post[]> =>
    (
      await database(
        (db) => db<{ row: Post }[]>`
      select to_jsonb(c) as row from comments c where reply_to = ${id} order by created_at, id`
      )
    ).map(({ row }) => row);
  const directPosts = async (sid: string): Promise<string[]> =>
    (
      await database(
        (db) => db<{ id: string }[]>`
      select id::text from comments where direct_session_id = ${sid} order by created_at, id`
      )
    ).map(({ id }) => id);
  function withTrail(error: unknown, label: string | undefined, mark = 0): Error {
    const lines = [error instanceof Error ? error.message : String(error)];
    if (label !== undefined) {
      const sent = turnsOf(label, mark).slice(-TRAIL_REQUESTS);
      lines.push(`${label}'s last requests to the stand-in model:`);
      lines.push(
        ...(sent.length === 0
          ? ["none"]
          : sent.map((turn) => `- ${newInputText(turn).slice(-TRAIL_CHARACTERS)}`))
      );
    }
    const traded = hostBroker?.calls ?? [];
    if (traded.length > 0)
      lines.push(`requests at the host's secrets broker: ${traded.join(", ")}`);
    return new Error(lines.join("\n"), { cause: error });
  }
  async function expectTaken(
    post: string,
    label: string,
    attempt = 1,
    at: Pick<DispatchStack, "readDatabase"> = running(stack, "the Dispatch stack")
  ): Promise<void> {
    const [taken] = await at.readDatabase(
      (db) => db<{ acceptances: number; events: number; body: string | null }[]>`
        select
          (select count(*)::int from comment_acceptances where comment_id = ${post}) as acceptances,
          (select count(*)::int from events
           where type = 'comment.accepted' and payload->>'comment_id' = ${post}
             and (payload->>'attempt')::int = ${attempt}) as events,
          (select body from comments where id = ${post}) as body`
    );
    expect(
      { acceptances: taken?.acceptances, events: taken?.events },
      `the take of attempt ${attempt} of ${post}: its acceptance row and its comment.accepted event`
    ).toEqual({ acceptances: 1, events: 1 });
    const body = taken?.body ?? "";
    const sent = turnsOf(label, 0);
    expect(
      sent.some((turn) => bringsAsOwnTurn(turn, post, body)),
      `a request of ${label} that brings ${post}'s stored body as the person's own message; ${label}'s last requests:\n${sent
        .slice(-TRAIL_REQUESTS)
        .map((turn) => `- ${newInputText(turn).slice(-TRAIL_CHARACTERS)}`)
        .join("\n")}`
    ).toBe(true);
  }
  async function expectWithdrawn(
    post: string,
    at: Pick<DispatchStack, "readDatabase"> = running(stack, "the Dispatch stack"),
    attempt = 1
  ): Promise<void> {
    const [withdrawn] = await at.readDatabase(
      (db) => db<{ withdrawn: boolean; events: number }[]>`
        select
          exists (
            select 1 from comment_deliveries
            where comment_id = ${post} and attempt = ${attempt} and withdrawn_at is not null
          ) as withdrawn,
          (select count(*)::int from events
           where type = 'comment.withdrawn' and payload->>'comment_id' = ${post}
             and (payload->>'attempt')::int = ${attempt}) as events`
    );
    expect(
      { withdrawn: withdrawn?.withdrawn, events: withdrawn?.events },
      `the withdrawal of attempt ${attempt} of ${post}: its withdrawn_at and its comment.withdrawn event`
    ).toEqual({ withdrawn: true, events: 1 });
  }
  async function expectNotWithdrawn(
    post: string,
    sid: string,
    what: string,
    at: Pick<DispatchStack, "readDatabase"> = running(stack, "the Dispatch stack")
  ): Promise<void> {
    const [read] = await at.readDatabase(
      (db) => db<{ attempts: number; withdrawn: number; events: number }[]>`
        select
          (select count(*)::int from comment_deliveries
           where comment_id = ${post} and session_id = ${sid}) as attempts,
          (select count(*)::int from comment_deliveries
           where comment_id = ${post} and session_id = ${sid} and withdrawn_at is not null) as withdrawn,
          (select count(*)::int from events
           where type = 'comment.withdrawn' and payload->>'comment_id' = ${post}) as events`
    );
    expect(read?.attempts, `${what}: its attempts to ${sid}`).toBeGreaterThan(0);
    expect(
      { withdrawn: read?.withdrawn, events: read?.events },
      `${what}: its attempts that hold a withdrawn_at, and its comment.withdrawn events`
    ).toEqual({ withdrawn: 0, events: 0 });
  }
  function expectNotInjected(label: string, mark: number, body: string, what: string): void {
    const turns = turnsOf(label, mark);
    expect(
      turns.flatMap((turn, at) => (readsOutsideLists(turn, body) ? [at] : [])),
      `${what}: the places, among ${turns.length} requests of ${label}, that bring its body`
    ).toEqual([]);
  }
  async function answerOfAttempt(post: string, target: string, attempt = 1): Promise<Post> {
    const answer = await until(
      `the answer of attempt ${attempt} of ${post} to ${target}`,
      async () => {
        const recorded = (await attemptsOf(post)).find(
          (each) => each.target === target && each.attempt === attempt
        );
        return recorded?.reply_id ? postOf(recorded.reply_id) : undefined;
      }
    ).catch((error: unknown) => {
      const sid = target.startsWith("session:") ? target.slice("session:".length) : undefined;
      const label = [...omp.values(), ...claude.values()].find((each) => each.sid === sid)?.label;
      const trailed = withTrail(error, label);
      const naming = (proxy?.requests ?? [])
        .filter((request) => request.path.includes(post))
        .map(
          (request) => `${request.status} ${request.method} ${request.path} (${request.userAgent})`
        );
      throw new Error(
        `${trailed.message}\nrequests naming ${post} through the proxy: ${naming.join(", ") || "none"}`,
        { cause: error }
      );
    });
    await running(proxy, "the recording proxy").settled();
    return answer;
  }
  const recordedSince = (mark: number): RecordedRequest[] =>
    running(proxy, "the recording proxy").requests.slice(mark);
  function expectNoMessageRoute(mark: number, row: string): void {
    const recorded = recordedSince(mark);
    console.log(
      `${row}: requests through the proxy:\n${recorded
        .map(
          (request) =>
            `  ${request.status} ${request.method} ${request.path} (${request.userAgent})`
        )
        .join("\n")}`
    );
    expect(
      recorded.filter((request) => isMessageRoute(request.path)),
      `${row}: requests to a message route`
    ).toEqual([]);
    expect(
      running(hostBroker, "the host's broker stand-in").calls,
      `${row}: requests at the host's secrets broker`
    ).toEqual([]);
  }
  const wrote = (mark: number, route: string, method = "POST"): RecordedRequest[] =>
    recordedSince(mark).filter(
      (request) => request.method === method && request.path === route && request.status < 300
    );
  async function expectWritten(mark: number, post: string): Promise<void> {
    const reported = () =>
      wrote(mark, `/api/v2/comments/${post}/deliveries/1/state`, "PUT").map(
        (request) => z.object({ state: z.string() }).parse(JSON.parse(request.body)).state
      );
    await until(`the write receipt of ${post}`, () =>
      reported().includes("written") ? true : undefined
    );
    expect(reported(), `what the session reported of ${post}: its take, then its receipt`).toEqual([
      "accepted",
      "written",
    ]);
    expect((await attemptsOf(post))[0]?.write_receipt).toBe("written");
  }
  function posted(run: DispatchRun): string {
    const id = /Posted comment ([0-9a-f-]{36})/.exec(run.stdout)?.[1];
    if (run.code !== 0 || id === undefined) {
      throw new Error(`dispatch comment exited ${run.code}: ${run.stderr}${run.stdout}`);
    }
    return id;
  }
  let personal: Promise<string> | undefined;
  const personsToken = (): Promise<string> => {
    personal ??= live
      .asPerson<{ token: string }>("POST", "/api/v1/me/agent-tokens", {
        name: "release-one-stack",
        scopes: ["person"],
      })
      .then((minted) => minted.token);
    return personal;
  };
  const directPost = (
    sid: string,
    input: Record<string, unknown>,
    asPerson: PersonRequest = live.asPerson
  ): Promise<Post> =>
    asPerson<Post>("POST", `/api/v2/agents/${encodeURIComponent(sid)}/comments`, {
      delivery: "steer",
      ...input,
    });
  async function cookieAt(url: string): Promise<string> {
    const answer = await fetch(`${url}/auth/_dev/signin?login=${encodeURIComponent(PERSON)}`, {
      redirect: "manual",
    });
    const cookie = answer.headers
      .getSetCookie()
      .find((header) => header.startsWith("dsession="))
      ?.split(";")[0];
    if (answer.status !== 302 || cookie === undefined) {
      throw new Error(
        `dev sign-in as ${PERSON} at ${url}: ${answer.status} ${await answer.text()}`
      );
    }
    return cookie;
  }
  let signedIn: Promise<string> | undefined;
  const personsCookie = (): Promise<string> => {
    signedIn ??= cookieAt(running(stack, "the Dispatch stack").url);
    return signedIn;
  };
  async function asPersonThroughProxy<T>(method: string, route: string, body: unknown): Promise<T> {
    const answer = await fetch(`${running(proxy, "the recording proxy").url}${route}`, {
      method,
      headers: {
        "Content-Type": "application/json",
        Cookie: await personsCookie(),
        Origin: running(stack, "the Dispatch stack").url,
      },
      body: JSON.stringify(body),
    });
    const text = await answer.text();
    if (!answer.ok)
      throw new Error(`${method} ${route} through the proxy: ${answer.status} ${text}`);
    return JSON.parse(text) as T;
  }
  const answered = new Set<string>();
  function answerDirectPosts(stand: StubModel): void {
    stand.answer(async (turn) => {
      const target =
        omp.get(turn.label) !== undefined
          ? { sid: session(turn.label).sid, host: "omp" as const }
          : claude.get(turn.label) !== undefined
            ? { sid: running(claude.get(turn.label), turn.label).sid, host: "claude" as const }
            : undefined;
      if (target === undefined || turn.afterTool || turn.newest.includes("<btw>")) return undefined;
      const said = JSON.stringify(turn.request.body["messages"] ?? null);
      const posts = await database(
        (db) => db<{ id: string; body: string }[]>`
        select id::text, body from comments
        where direct_session_id = ${target.sid} and author->>'kind' = 'user'
          and reply_to is null and deleted_at is null
        order by created_at desc`
      );
      const post = posts.find(
        (each) => !answered.has(each.id) && said.includes(JSON.stringify(each.body).slice(1, -1))
      );
      if (post === undefined) return undefined;
      answered.add(post.id);
      return [
        shellStep(
          target.host,
          `dispatch comment --reply-to ${post.id} --body '${answerOf(turn.label)}'`
        ),
      ];
    });
  }
  function answerRewriteAndDefine(stand: StubModel): void {
    stand.answer((turn) => {
      if (turn.label !== DISPATCH_MODEL_LABEL) return undefined;
      const system = JSON.stringify(turn.request.body["system"] ?? null);
      if (system.includes("You define words for a reader.")) {
        const definitions = [
          { links: [], meaning: "The first build a change reaches.", words: DEFINED_WORD },
        ];
        return [{ type: "text", text: JSON.stringify({ definitions }) }];
      }
      if (system.includes("You write a text again for its reader.")) {
        const options = ASK_OPTIONS.map((option) => ({ ...option, description: "" }));
        return [
          {
            type: "text",
            text: JSON.stringify({
              body: "Roll the canary back before the merge freeze?",
              multiple: false,
              options,
            }),
          },
        ];
      }
      return undefined;
    });
  }
  const stand = (): StubModel => running(model, "the stand-in model");
  const RoleAnswer = z.object({ holder: z.string().optional() });
  async function claimRole(s: OmpSession, claimed: string): Promise<void> {
    const asked = `Claim role ${claimed}.`;
    stand().answer((turn) =>
      turn.label === s.label && !turn.afterTool && newInputText(turn).includes(asked)
        ? [
            {
              type: "tool_use",
              name: "envoy_role_set",
              input: { i: "Claiming the role", role: claimed },
            },
          ]
        : undefined
    );
    await s.prompt(asked);
    const listening = running(sessionStack, "the session stack");
    await until(`${s.label} to hold ${claimed}`, async () => {
      const answer = await listenerGet(listening, `/v1/roles/${encodeURIComponent(claimed)}`);
      return answer.ok && RoleAnswer.parse(await answer.json()).holder === s.sid;
    });
  }
  const turnsOf = (label: string, mark: number): ModelTurn[] =>
    stand()
      .turns.slice(mark)
      .filter((turn) => turn.label === label);
  const takingTurn = (label: string, mark: number, body: string): Promise<ModelTurn> =>
    until(`the request of ${label} that takes "${body}"`, () =>
      turnsOf(label, mark).find((turn) => newInputText(turn).includes(body))
    ).catch((error: unknown) => {
      throw withTrail(error, label, mark);
    });
  async function promptedTurn(s: OmpSession, prompt: string): Promise<ModelTurn> {
    const said = `${prompt} ${randomUUID()}`;
    const mark = stand().turns.length;
    await s.prompt(said);
    return until(`${s.label}'s turn on "${said}"`, () =>
      turnsOf(s.label, mark).find((turn) => !turn.afterTool && newInputText(turn).includes(said))
    );
  }
  async function withHeldTurn<T>(
    s: OmpSession,
    release: readonly Block[],
    during: (turnId: string) => Promise<T>
  ): Promise<T> {
    const prompt = `Hold this turn ${randomUUID()}`;
    const gate = Promise.withResolvers<void>();
    stand().answer(async (turn) => {
      if (turn.label !== s.label || turn.afterTool || !newInputText(turn).includes(prompt))
        return undefined;
      await gate.promise;
      return release;
    });
    const view = await watchAgentStream(running(envoy, "the Envoy stack").natsUrl, s.sid);
    try {
      await s.prompt(prompt);
      const turnId = await until(`${s.label}'s held turn on its live view`, () =>
        view.runningTurn()
      );
      return await during(turnId);
    } finally {
      gate.resolve();
      await view.stop();
    }
  }
  const deliveredTo = (sid: string, post: string): Promise<true> =>
    until(`a frame of ${post} on ${sid}'s subject`, () =>
      framesOf(running(frames, "the frame capture"), sid, post).length > 0 ? true : undefined
    );
  const mentionOf = (target: string, body: string): Promise<Post> =>
    live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body,
      mentions: [{ target }],
      delivery: "steer",
    });
  const requestAt =
    (url: string, headers: () => Promise<Record<string, string>>): PersonRequest =>
    async <T>(method: string, route: string, body?: unknown): Promise<T> => {
      const answer = await fetch(`${url}${route}`, {
        method,
        headers: { "Content-Type": "application/json", ...(await headers()) },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      const text = await answer.text();
      if (!answer.ok) throw new Error(`${method} ${url}${route}: ${answer.status} ${text}`);
      return (text === "" ? undefined : JSON.parse(text)) as T;
    };
  const personAt = (url: string): PersonRequest =>
    requestAt(url, async () => ({ "X-Dispatch-User": PERSON }));
  const signedInAt = (url: string): PersonRequest => {
    let cookie: Promise<string> | undefined;
    return requestAt(url, async () => {
      cookie ??= cookieAt(url);
      return { Cookie: await cookie, Origin: url };
    });
  };
  async function issueAt(person: PersonRequest, project: string, title: string): Promise<string> {
    await person("POST", "/api/v1/projects", { key: project, name: `${project} project` });
    const { key } = z.object({ key: z.string() }).parse(
      await person("POST", "/api/v1/issues", {
        project,
        title,
        force: true,
        spec: "# Design\n\nThe design, as it stands.\n",
      })
    );
    await person("PATCH", `/api/v1/issues/${key}`, { status: "in_progress" });
    return key;
  }
  const answersOf = async (
    person: PersonRequest,
    sid: string,
    query: string
  ): Promise<AnswerItem[]> =>
    z
      .object({ items: z.array(AnswerItem).nullish() })
      .parse(await person("GET", `/api/v1/agents/${encodeURIComponent(sid)}/answers?${query}`))
      .items ?? [];
  function baseBinary(): string {
    if (DISPATCH_BASE_BINARY === undefined || DISPATCH_BASE_BINARY === "") {
      throw new Error(
        "DISPATCH_BASE_BINARY names no base build; the runner resolves its declared input"
      );
    }
    return DISPATCH_BASE_BINARY;
  }
  async function startBaseFirst(
    work: string,
    binary: string,
    listenerUrl: string
  ): Promise<DispatchStack> {
    const base = await startDispatchStack({
      work,
      binary,
      natsUrl: running(envoy, "the Envoy stack").natsUrl,
      ...(DISPATCH_RELEASE_ONE_WEB_DIST ? { webDist: DISPATCH_RELEASE_ONE_WEB_DIST } : {}),
      env: {
        ENVOY_URL: listenerUrl,
        ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
        DISPATCH_SIGNING_KEY: fixtureSecret("sig"),
      },
    });
    try {
      await holdsPublisher(base.log, "the base");
      await baseKeyFillEnded(base);
    } catch (error) {
      await base.stop();
      throw error;
    }
    return base;
  }
  async function baseKeyFillEnded(base: DispatchStack): Promise<void> {
    await base.readDatabase((db) => db`update key_fill_control set duty = 1`);
    await until("the base's key fill to end each step that release 1's migration waits for", () =>
      base.readDatabase(async (db) => {
        const [ended] = await db<{ steps: number }[]>`
          select count(*)::int as steps from key_fills
          where done_at is not null and table_name in
            ('artifact_versions', 'artifacts', 'asks', 'answer_agreements', 'decision_keeps')`;
        return ended?.steps === 5;
      })
    );
  }
  const holdsPublisher = (log: string, who: string): Promise<true> =>
    until(`${who} to take the outbox's publisher hold`, () =>
      readFileSync(log, "utf8").includes("dispatch outbox: took the publisher hold")
    );

  async function startRollout(local: Cleanup): Promise<Rollout> {
    const listener = running(envoy, "the Envoy stack");
    const head = await phase("S5 declared Dispatch binary", dispatchServer);
    const base = await phase("S5 base Dispatch stack and publisher hold", () =>
      startBaseFirst(rolloutDirectory, baseBinary(), listener.envoyUrl)
    );
    local.push(() => base.stop());
    const release1Process = await phase("S5 head Dispatch process", () =>
      base.startProcess({ binary: head, env: { ENVOY_URL: listener.envoyUrl } })
    );
    const release1 = personAt(release1Process.url);
    const issue = await phase("S5 rollout project and issue", () =>
      issueAt(release1, "ROLL", "Roll release 1 out beside the base")
    );
    const proxy = await phase("S5 Dispatch recording proxy", () =>
      startRecordingProxy(() => release1Process.url)
    );
    local.push(() => proxy.stop());
    const s5 = await phase("Oh My Pi S5", () =>
      startOmpSession(
        running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
        "S5",
        sessionStackAt(proxy.url, base.token),
        local
      )
    );
    return {
      base,
      release1Process,
      release1,
      atBase: personAt(base.url),
      issue,
      proxy,
      s5,
    };
  }

  const sessionStackAt = (dispatchUrl: string, token = fixtureSecret("dsp")): SessionStack => ({
    envoyUrl: running(envoy, "the Envoy stack").envoyUrl,
    envoyToken: running(identity, "the listener identity").sessionToken,
    natsUrl: natsProxy?.url ?? running(envoy, "the Envoy stack").natsUrl,
    dispatchUrl,
    token,
    model: stand(),
    bin: dispatchCommandBin(scratch),
    extension: piEnvoy,
  });

  async function phase<T>(name: string, start: () => T | Promise<T>): Promise<T> {
    const began = performance.now();
    try {
      return await start();
    } finally {
      console.log(
        `release-one-stack ${lane}: ${name}: ${(performance.now() - began).toFixed(1)} ms`
      );
    }
  }

  async function start(): Promise<void> {
    const began = performance.now();
    const owed = selectedRows().reduce((sum, each) => sum + each.budget, 0);
    const end = Math.min(laneEnd() - owed, began + longest);
    if (end <= began) {
      throw new Error(
        `the lane's rows are owed ${owed} ms, and ${Math.round(laneEnd() - began)} ms are left before the lane's end: none is left for its setup`
      );
    }
    restartRowGuard(guardFor(end - began));
    try {
      await startStack();
    } finally {
      const now = performance.now();
      console.log(
        `release-one-stack ${lane}: setup ended ${now.toFixed(0)} ms after this process began, ${(laneEnd() - now).toFixed(0)} ms before the lane's end; its rows are owed ${owed} ms`
      );
    }
    const over = performance.now() - end;
    if (over > 0) {
      throw new Error(
        `the lane's setup ran ${Math.round(over)} ms past its end, the lane's end less its rows' budgets (${owed} ms), or Bun's timeout of the hook less ${BUN_TIMEOUT_MARGIN_MS} ms where that comes first`
      );
    }
  }

  async function startStack(): Promise<void> {
    const ompLabels = setup.omp ?? [];
    const claudeLabels = setup.claude ?? [];
    const copies: (() => Promise<void>)[] = [];
    if (ompLabels.length > 0 || setup.ompRows) {
      if (!LEGION_TEST_OMP) {
        throw new Error("LEGION_TEST_OMP names no Oh My Pi binary; the stack's sessions need one");
      }
      const scratchPlugin = path.join(scratch, "pi-envoy-plugin");
      const runfile = path.join(
        running(process.env["TEST_SRCDIR"], "TEST_SRCDIR"),
        setup.olderPlugins
          ? path.dirname(
              running(
                process.env["BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_OLDER_PI_ENVOY_MANIFEST"],
                "BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_OLDER_PI_ENVOY_MANIFEST"
              )
            )
          : path.join(
              running(
                process.env["BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_PI_ENVOY_PLUGIN"],
                "BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_PI_ENVOY_PLUGIN"
              ),
              "package"
            )
      );
      copies.push(async () => {
        piEnvoy = await phase("pi-envoy plugin copy", async () =>
          builtPiEnvoy(await ownPluginCopy(runfile, scratchPlugin))
        );
      });
    }
    if (claudeLabels.length > 0 || setup.claudeRows) {
      if (!LEGION_TEST_CLAUDE) {
        throw new Error(
          "LEGION_TEST_CLAUDE names no Claude Code binary; the stack's sessions need one"
        );
      }
      const runfile = setup.olderPlugins
        ? path.join(
            running(process.env["TEST_SRCDIR"], "TEST_SRCDIR"),
            running(
              process.env["BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_OLDER_CLAUDE_MANIFEST"],
              "BUN_RUNNER_RUNFILE_ONLY_RELEASE_ONE_OLDER_CLAUDE_MANIFEST"
            ),
            ".."
          )
        : running(process.env["RELEASE_ONE_CLAUDE_PLUGIN"], "RELEASE_ONE_CLAUDE_PLUGIN");
      copies.push(async () => {
        plugin = await phase("Claude Code plugin copy", () =>
          ownPluginCopy(runfile, path.join(scratch, "claude-plugin"))
        );
      });
    }
    hostBroker = startHostBroker(scratch);
    Object.assign(process.env, hostBroker.env);
    await together([...copies, startServers]);
    if (setup.baseFirst) return;

    const sessions = sessionStackAt(
      running(proxy, "the recording proxy").url,
      running(stack, "the Dispatch stack").token
    );
    sessionStack = sessions;
    if (setup.issue) {
      await phase("project and issue", async () => {
        await live.asPerson("POST", "/api/v1/projects", {
          key: PROJECT,
          name: `${PROJECT} project`,
        });
        issue = (await live.createIssue(PROJECT, "Ship release 1 beside the base")).key;
        role = `legion-${PROJECT.toLowerCase()}-${issue.toLowerCase()}-reviewer`;
      });
    }
    for (const label of ompLabels) {
      omp.set(
        label,
        await phase(`Oh My Pi ${label}`, () =>
          startOmpSession(running(LEGION_TEST_OMP, "LEGION_TEST_OMP"), label, sessions, cleanup)
        )
      );
    }
    for (const label of claudeLabels) {
      claude.set(
        label,
        await phase(`Claude Code ${label}`, () =>
          startClaudeSession(
            running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
            plugin,
            label,
            randomUUID(),
            sessions,
            cleanup
          )
        )
      );
    }
    const { claimant, reviewer } = setup;
    await Promise.all([
      claimant === undefined
        ? undefined
        : phase(`${claimant}'s issue claim`, async () => {
            const claimed = await live.runAs(session(claimant).sid, "claim", ["--issue", issue]);
            if (claimed.code !== 0) {
              throw new Error(
                `${claimant}'s dispatch claim exited ${claimed.code}: ${claimed.stderr}${claimed.stdout}`
              );
            }
          }),
      reviewer === undefined
        ? undefined
        : phase(`${reviewer}'s reviewer role`, () => claimRole(session(reviewer), role)),
    ]);
  }

  async function startServers(): Promise<void> {
    identity = await phase("listener identity", () => startListenerIdentity(scratch));
    envoy = await phase("Envoy stack", () =>
      startEnvoyStack({
        work: envoyDirectory,
        listenerEnv: running(identity, "the listener identity").listenerEnv,
      })
    );
    model = await phase("stub model", () => startStubModel());
    if (setup.frames) {
      frames = await phase("frame capture", () =>
        captureFrames(running(envoy, "the Envoy stack").natsUrl)
      );
    }
    if (setup.baseFirst) return;

    if (!setup.olderPlugins) answerDirectPosts(model);
    if (setup.rewriteDefine) answerRewriteAndDefine(model);
    const listenerUrl = envoy.envoyUrl;
    if (setup.listenerProxy) {
      envoyProxy = await phase("listener recording proxy", () =>
        startRecordingProxy(() => listenerUrl, {
          before: ({ path: route, body }) => {
            const held =
              route === "/v1/messages/send"
                ? [...heldSends].find(([text]) => body.includes(text))
                : undefined;
            if (held === undefined) return undefined;
            const [text, gate] = held;
            waitingSends.add(text);
            return gate.promise.then(() => "forward" as const);
          },
        })
      );
    }
    if (setup.frameHold) {
      const { natsHostPort } = envoy;
      natsProxy = await phase("session NATS proxy", () =>
        startRelayFrameHold(natsHostPort, heldFrames)
      );
    }
    const server = await phase("declared Dispatch binary", dispatchServer);
    stack = await phase("cookie Dispatch stack", () =>
      startDispatchStack({
        work: directories.stack,
        server,
        identity: "cookie-dev-signin",
        natsUrl: running(envoy, "the Envoy stack").natsUrl,
        ...(DISPATCH_RELEASE_ONE_WEB_DIST ? { webDist: DISPATCH_RELEASE_ONE_WEB_DIST } : {}),
        env: {
          ENVOY_URL: envoyProxy?.url ?? listenerUrl,
          ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
          ...(setup.baseProcess ? { DISPATCH_DEV_SIGNIN_SHARED_KEY: fixtureSecret("signin") } : {}),
          ...(setup.rewriteDefine
            ? {
                DISPATCH_TEST_HOOKS: "1",
                DISPATCH_TEST_MODEL_URL: stand().root,
                DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
                DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "stand-in-rewrite-define",
                DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
              }
            : {}),
        },
      })
    );
    const dispatch = stack;
    proxy = await phase("Dispatch recording proxy", () => startRecordingProxy(() => dispatch.url));
  }

  async function stop(): Promise<void> {
    await phase("stop", async () => {
      for (const gate of heldSends.values()) gate.resolve();
      for (const step of cleanup.splice(0).reverse()) await step();
      await frames?.stop();
      await proxy?.stop();
      await stack?.stop();
      await envoyProxy?.stop();
      await natsProxy?.stop();
      await envoy?.stop();
      await model?.stop();
      await identity?.stop();
      await hostBroker?.stop();
    });
    const now = performance.now();
    console.log(
      `release-one-stack ${lane}: stopped ${now.toFixed(0)} ms after this process began, ${(deadlineEnd() - now).toFixed(0)} ms before the deadline's end`
    );
  }

  return {
    start,
    stop,
    baseKeyFillEnded,
    phase,
    row,
    limitRow,
    asPersonThroughProxy,
    session,
    database,
    attemptsOf,
    postOf,
    repliesTo,
    directPosts,
    answerOfAttempt,
    expectTaken,
    expectWritten,
    expectWithdrawn,
    expectNotWithdrawn,
    expectNotInjected,
    recordedSince,
    expectNoMessageRoute,
    wrote,
    posted,
    personsToken,
    directPost,
    answered,
    stand,
    turnsOf,
    takingTurn,
    promptedTurn,
    withHeldTurn,
    deliveredTo,
    mentionOf,
    personAt,
    signedInAt,
    issueAt,
    answersOf,
    baseBinary,
    startRollout,
    holdsPublisher,
    sessionStackAt,
    baseDirectory,
    dispatchServer,
    scratch,
    cleanup,
    heldSends,
    waitingSends,
    heldFrames,
    omp,
    claude,
    live,
    get identity() {
      return identity;
    },
    get envoy() {
      return envoy;
    },
    get stack() {
      return stack;
    },
    get proxy() {
      return proxy;
    },
    get envoyProxy() {
      return envoyProxy;
    },
    get model() {
      return model;
    },
    get frames() {
      return frames;
    },
    get sessionStack() {
      return sessionStack;
    },
    get plugin() {
      return plugin;
    },
    get issue() {
      return issue;
    },
    get role() {
      return role;
    },
  };
}

export type StackHarness = ReturnType<typeof createStackHarness>;
