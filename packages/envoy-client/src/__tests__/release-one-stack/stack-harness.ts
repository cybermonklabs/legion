import { expect } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { useRowGuard } from "@legion/test-fixtures/deadline";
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
  answersListsIn,
  type ClaudeSession,
  captureFrames,
  DISPATCH_MODEL_LABEL,
  dispatchCommandBin,
  type FrameCapture,
  framesOf,
  isMessageRoute,
  type ListenerIdentity,
  type ModelTurn,
  newestText,
  type OmpSession,
  type RecordedRequest,
  type RecordingProxy,
  type SessionStack,
  type StubModel,
  shellStep,
  startClaudeSession,
  startListenerIdentity,
  startOmpSession,
  startRecordingProxy,
  startStubModel,
  watchAgentStream,
} from "../../../test/release-one-stack";

export const {
  LEGION_TEST_OMP,
  LEGION_TEST_CLAUDE,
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
export const BASE_FIRST_LIMIT_MS = 45_000;
export const STEP_18_ROW =
  "c-rollout: a release-1 plugin reading a base process holds and drops the base's unmarked posts it received";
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

type Lane = "mentions" | "direct" | "claude" | "browser" | "base-first";
type PersonRequest = <T>(method: string, route: string, body?: unknown) => Promise<T>;
const AnswerItem = z.object({ id: z.string(), kind: z.string(), targeted: z.boolean().optional() });
type AnswerItem = z.infer<typeof AnswerItem>;

export function createStackHarness(lane: Lane) {
  const directories = useDispatchCliDirectories();
  const envoyDirectory = useEnvoyStackDirectory();
  const baseDirectory = useDispatchStackDirectory();
  const rolloutDirectory = useDispatchStackDirectory();
  const scratch = temporaryDirectory(`release-one-stack-${lane}`);
  const dispatchServer = useDispatchServerBuild();
  const cleanup: Cleanup = [];
  let identity: ListenerIdentity | undefined;
  let envoy: EnvoyStack | undefined;
  let stack: DispatchStack | undefined;
  let proxy: RecordingProxy | undefined;
  let envoyProxy: RecordingProxy | undefined;
  let model: StubModel | undefined;
  let frames: FrameCapture | undefined;
  let sessionStack: SessionStack | undefined;
  let plugin = "";
  let issue = "";
  let role = "";
  const heldSends = new Map<string, Gate<void>>();
  const omp = new Map<string, OmpSession>();
  const claude = new Map<string, ClaudeSession>();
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
  const answerOfAttempt = (post: string, target: string, attempt = 1): Promise<Post> =>
    until(`the answer of attempt ${attempt} of ${post} to ${target}`, async () => {
      const recorded = (await attemptsOf(post)).find(
        (each) => each.target === target && each.attempt === attempt
      );
      return recorded?.reply_id ? postOf(recorded.reply_id) : undefined;
    });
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
  }
  const wrote = (mark: number, route: string, method = "POST"): RecordedRequest[] =>
    recordedSince(mark).filter(
      (request) => request.method === method && request.path === route && request.status < 300
    );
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
  const directPost = (sid: string, input: Record<string, unknown>): Promise<Post> =>
    live.asPerson<Post>("POST", `/api/v1/agents/${encodeURIComponent(sid)}/comments`, {
      delivery: "steer",
      ...input,
    });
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
      const said = JSON.stringify(turn.request.body.messages ?? null);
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
      const system = JSON.stringify(turn.request.body.system ?? null);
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
      turn.label === s.label && !turn.afterTool && newestText(turn).includes(asked)
        ? [
            {
              type: "tool_use",
              name: "envoy_role_set",
              input: { i: "Claiming the role", role: claimed },
            },
          ]
        : undefined
    );
    s.send({ type: "prompt", message: asked });
    const listener = running(envoy, "the Envoy stack").envoyUrl;
    await until(`${s.label} to hold ${claimed}`, async () => {
      const answer = await fetch(`${listener}/v1/roles/${encodeURIComponent(claimed)}`);
      return answer.ok && RoleAnswer.parse(await answer.json()).holder === s.sid;
    });
  }
  const turnsOf = (label: string, mark: number): ModelTurn[] =>
    stand()
      .turns.slice(mark)
      .filter((turn) => turn.label === label);
  const takingTurn = (label: string, mark: number, body: string): Promise<ModelTurn> =>
    until(`the request of ${label} that takes "${body}"`, () =>
      turnsOf(label, mark).find((turn) => newestText(turn).includes(body))
    );
  function expectNotListed(turns: readonly ModelTurn[], body: string, what: string): void {
    const listing = turns.flatMap((turn, at) =>
      answersListsIn(turn).some((list) => list.includes(body)) ? [at] : []
    );
    expect(
      listing,
      `${what}: the places, among ${turns.length} requests, whose lists hold it`
    ).toEqual([]);
  }
  async function promptedTurn(s: OmpSession, prompt: string): Promise<ModelTurn> {
    await s.settled();
    const said = `${prompt} ${randomUUID()}`;
    const mark = stand().turns.length;
    s.send({ type: "prompt", message: said });
    return until(`${s.label}'s turn on "${said}"`, () =>
      turnsOf(s.label, mark).find((turn) => !turn.afterTool && newestText(turn).includes(said))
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
      if (turn.label !== s.label || turn.afterTool || !newestText(turn).includes(prompt))
        return undefined;
      await gate.promise;
      return release;
    });
    const view = await watchAgentStream(running(envoy, "the Envoy stack").natsUrl, s.sid);
    try {
      await s.settled();
      s.send({ type: "prompt", message: prompt });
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
  const personAt =
    (url: string): PersonRequest =>
    async <T>(method: string, route: string, body?: unknown): Promise<T> => {
      const answer = await fetch(`${url}${route}`, {
        method,
        headers: { "Content-Type": "application/json", "X-Dispatch-User": PERSON },
        ...(body === undefined ? {} : { body: JSON.stringify(body) }),
      });
      const text = await answer.text();
      if (!answer.ok) throw new Error(`${method} ${url}${route}: ${answer.status} ${text}`);
      return (text === "" ? undefined : JSON.parse(text)) as T;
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
      nats: running(envoy, "the Envoy stack").natsUrl,
      ...(DISPATCH_RELEASE_ONE_WEB_DIST ? { webDist: DISPATCH_RELEASE_ONE_WEB_DIST } : {}),
      env: {
        ENVOY_URL: listenerUrl,
        ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
        DISPATCH_SIGNING_KEY: fixtureSecret("sig"),
      },
    });
    try {
      await until("the base to take the outbox's publisher hold", () =>
        readFileSync(base.log, "utf8").includes("dispatch outbox: took the publisher hold")
      );
    } catch (error) {
      await base.stop();
      throw error;
    }
    return base;
  }

  const sessionStackAt = (dispatchUrl: string, token = fixtureSecret("dsp")): SessionStack => ({
    envoyUrl: running(envoy, "the Envoy stack").envoyUrl,
    natsUrl: running(envoy, "the Envoy stack").natsUrl,
    dispatchUrl,
    token,
    model: stand(),
    bin: dispatchCommandBin(scratch),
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
    useRowGuard(45_000);
    const labels = {
      mentions: ["A", "B", "C", "T"],
      direct: ["S", "T"],
      claude: [],
      browser: ["S"],
      "base-first": [],
    }[lane];
    if ((labels.length > 0 || lane === "base-first") && !LEGION_TEST_OMP) {
      throw new Error("LEGION_TEST_OMP names no Oh My Pi binary; the stack's sessions need one");
    }
    if (lane === "direct" || lane === "claude" || lane === "base-first") {
      if (!LEGION_TEST_CLAUDE) {
        throw new Error(
          "LEGION_TEST_CLAUDE names no Claude Code binary; the stack's sessions need one"
        );
      }
      plugin = running(process.env.RELEASE_ONE_CLAUDE_PLUGIN, "RELEASE_ONE_CLAUDE_PLUGIN");
    }
    identity = await phase("listener identity", () => startListenerIdentity(scratch));
    envoy = await phase("Envoy stack", () =>
      startEnvoyStack({
        work: envoyDirectory,
        listenerEnv: running(identity, "the listener identity").listenerEnv,
      })
    );
    model = await phase("stub model", () => startStubModel());
    if (lane === "mentions" || lane === "direct" || lane === "base-first") {
      frames = await phase("frame capture", () =>
        captureFrames(running(envoy, "the Envoy stack").natsUrl)
      );
    }
    if (lane === "base-first") return;

    answerDirectPosts(model);
    if (lane === "mentions") answerRewriteAndDefine(model);
    const listenerUrl = envoy.envoyUrl;
    if (lane === "direct") {
      envoyProxy = await phase("listener recording proxy", () =>
        startRecordingProxy(() => listenerUrl, {
          before: ({ path: route, body }) =>
            route === "/v1/messages/send"
              ? [...heldSends]
                  .find(([text]) => body.includes(text))?.[1]
                  .promise.then(() => "forward" as const)
              : undefined,
        })
      );
    }
    const server = await phase("declared Dispatch binary", dispatchServer);
    stack = await phase("cookie Dispatch stack", () =>
      startDispatchStack({
        work: directories.stack,
        server,
        identity: "cookie-dev-signin",
        nats: running(envoy, "the Envoy stack").natsUrl,
        ...(DISPATCH_RELEASE_ONE_WEB_DIST ? { webDist: DISPATCH_RELEASE_ONE_WEB_DIST } : {}),
        env: {
          ENVOY_URL: envoyProxy?.url ?? listenerUrl,
          ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
          ...(lane === "mentions"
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
    sessionStack = sessionStackAt(proxy.url, stack.token);
    if (lane !== "browser") {
      await phase("project and issue", async () => {
        await live.asPerson("POST", "/api/v1/projects", {
          key: PROJECT,
          name: `${PROJECT} project`,
        });
        issue = (await live.createIssue(PROJECT, "Ship release 1 beside the base")).key;
        role = `legion-${PROJECT.toLowerCase()}-${issue.toLowerCase()}-reviewer`;
      });
    }
    for (const label of labels) {
      omp.set(
        label,
        await phase(`Oh My Pi ${label}`, () =>
          startOmpSession(
            running(LEGION_TEST_OMP, "LEGION_TEST_OMP"),
            label,
            running(sessionStack, "the session stack"),
            cleanup
          )
        )
      );
    }
    if (lane === "claude") {
      claude.set(
        "S2",
        await phase("Claude Code S2", () =>
          startClaudeSession(
            running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
            plugin,
            "S2",
            randomUUID(),
            running(sessionStack, "the session stack"),
            cleanup
          )
        )
      );
    }
    if (lane === "mentions") {
      await phase("B's issue claim", async () => {
        const claimed = await live.runAs(session("B").sid, "claim", ["--issue", issue]);
        if (claimed.code !== 0) {
          throw new Error(
            `B's dispatch claim exited ${claimed.code}: ${claimed.stderr}${claimed.stdout}`
          );
        }
      });
      await phase("C's reviewer role", () => claimRole(session("C"), role));
    }
  }

  async function stop(): Promise<void> {
    for (const gate of heldSends.values()) gate.resolve();
    for (const step of cleanup.splice(0).reverse()) await step();
    await frames?.stop();
    await proxy?.stop();
    await stack?.stop();
    await envoyProxy?.stop();
    await envoy?.stop();
    await model?.stop();
    await identity?.stop();
  }

  return {
    start,
    stop,
    phase,
    session,
    database,
    attemptsOf,
    postOf,
    repliesTo,
    directPosts,
    answerOfAttempt,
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
    expectNotListed,
    promptedTurn,
    withHeldTurn,
    deliveredTo,
    mentionOf,
    personAt,
    issueAt,
    answersOf,
    baseBinary,
    startBaseFirst,
    sessionStackAt,
    baseDirectory,
    rolloutDirectory,
    dispatchServer,
    scratch,
    cleanup,
    heldSends,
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
