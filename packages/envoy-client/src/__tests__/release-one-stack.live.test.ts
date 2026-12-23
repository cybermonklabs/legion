import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { mkdir, readFile } from "node:fs/promises";
import * as path from "node:path";
import { restartRowGuard, useRowGuard } from "@legion/test-fixtures/deadline";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { SQL } from "bun";
import { z } from "zod";
import type { Block, Cleanup } from "../../../pi-shared/test/omp-harness";
import {
  type DispatchCliLive,
  type DispatchRun,
  dispatchCliLive,
  useDispatchCliDirectories,
} from "../../test/dispatch-cli-live";
import {
  type DispatchStack,
  dispatchStackEnabled,
  startDispatchStack,
  useDispatchServerBuild,
  useDispatchStackDirectory,
} from "../../test/dispatch-stack";
import {
  type EnvoyStack,
  envoyStackEnabled,
  startEnvoyStack,
  useEnvoyStackDirectory,
} from "../../test/envoy-stack";
import {
  answersListsIn,
  buildClaudePlugin,
  type ClaudeSession,
  captureFrames,
  currentAnswers,
  DISPATCH_MODEL_LABEL,
  dispatchCommandBin,
  type FrameCapture,
  framesOf,
  isMessageRoute,
  type ListenerIdentity,
  type ModelTurn,
  newestText,
  type OmpSession,
  publishForgedPost,
  type RecordedRequest,
  type RecordingProxy,
  type SessionStack,
  type StubModel,
  sessionStartList,
  shellStep,
  startClaudeSession,
  startListenerIdentity,
  startOmpSession,
  startRecordingProxy,
  startStubModel,
  timesIn,
  watchAgentStream,
} from "../../test/release-one-stack";

// Release 1's checks on a local stack, with real sessions where only real sessions show the step:
// a Dispatch server of this checkout on a database of its own, cookie identity with dev sign-in,
// the stack's NATS and the real Envoy listener, which takes Dispatch's sends on an identity of the
// test's own issuer; real Oh My Pi sessions with this checkout's pi-envoy (A, B, C, S, T, S5) and
// real Claude Code sessions with this checkout's claude-envoy (S2, U, S3), every model turn
// answered by one stand-in, Dispatch's own Rewrite and Define calls among them. Each session, and
// every `dispatch` command a row runs, reaches Dispatch through a recording proxy; Dispatch reaches
// the listener through another, which can hold one post's send; and every frame stored on a
// session's subject is captured, so a row reads the routes its posts and answers took, the frames
// its sessions were sent and the lists of people's answers each session's model read. The rows
// that need the base build beside release 1 run on stacks of their own whose first process is the
// base. The rows are the c-agent-mention, c-direct-post, c-one-frame-family and c-message-acts
// checks of release 1's Verification and c-rollout's step 18, each titled by its check. The runner
// (scripts/release-one-stack-run.sh) gives the file the base build, the built web app and the
// contracts the browser step's child loads.

const {
  LEGION_TEST_OMP,
  LEGION_TEST_CLAUDE,
  DISPATCH_BASE_BINARY,
  DISPATCH_RELEASE_ONE_WEB_DIST,
  TEST_TMPDIR,
  PATH: SHELL_PATH = "",
} = process.env;

/** The person who owns the project, signs in at the stack, and writes every person's post. */
const PERSON = "alice";
const PROJECT = "STACK";
/** The session a person's own token runs under, whose posts are the person's. */
const DESK = "session-release-one-desk";

/** The stack row of packages/dispatch/e2e/agents-direct-post.e2e.ts, by its title. */
const BROWSER_ROW =
  "c-direct-post: a person's Send from the Agents page reaches the stack's session";

/** What every session's stand-in turn says when it answers a direct post. */
const answerOf = (label: string): string => `The stand-in answered for ${label}.`;

/** The question T asks, whose Rewrite and whose word's Define each send T a side question. */
const ASK_QUESTION = "Should the canary roll back before the merge freeze?";
const ASK_OPTIONS = [{ label: "Roll back" }, { label: "Keep it" }];
/** The word of T's question a person asks Dispatch to define. */
const DEFINED_WORD = "canary";

/** How long the base-process row waits for its answer at the head (f-rollout line 8). */
const BASE_ANSWER_LIMIT_MS = 120_000;

/** How long the stack's start, its sessions' among them, may take. */
const SETUP_LIMIT_MS = 600_000;

/** How long a row on a stack of its own whose first process is the base may take: it starts that
 *  stack, release 1 beside the base and a session, and runs three rounds of posts on it. */
const BASE_FIRST_LIMIT_MS = 600_000;

/** The row of c-rollout's step 18, by the title Verification names it with. */
const STEP_18_ROW =
  "c-rollout: a release-1 plugin reading a base process holds and drops the base's unmarked posts it received";

/** A v1 or v2 read of a session's answers. */
const ANSWERS_ROUTE = /^\/api\/v[12]\/agents\/[^/]+\/answers$/;

/** The stand-in's answer to a turn a Stop ended. */
const STOPPED: readonly Block[] = [{ type: "text", text: "Stopped." }];

const directories = useDispatchCliDirectories();
const envoyDirectory = useEnvoyStackDirectory();
const baseDirectory = useDispatchStackDirectory();
const rolloutDirectory = useDispatchStackDirectory();
const scratch = temporaryDirectory("release-one-stack");
const dispatchServer = useDispatchServerBuild();

const enabled = dispatchStackEnabled && envoyStackEnabled;

describe.skipIf(!enabled)("release 1 on a local stack with real sessions", () => {
  const cleanup: Cleanup = [];
  let identity: ListenerIdentity | undefined;
  let envoy: EnvoyStack | undefined;
  let stack: DispatchStack | undefined;
  let proxy: RecordingProxy | undefined;
  /** The proxy Dispatch reaches the listener through, which holds a send a row names. */
  let envoyProxy: RecordingProxy | undefined;
  /** A send to the listener the envoy proxy holds until a row lets it go. */
  interface HeldSend {
    readonly promise: Promise<void>;
    resolve(): void;
  }
  /** The sends the envoy proxy holds, by a text their body holds. */
  const heldSends = new Map<string, HeldSend>();
  /** A request a proxy holds until a row lets it go, with what the proxy then does. */
  interface Gate<T> {
    readonly promise: Promise<T>;
    resolve(value: T): void;
  }
  let model: StubModel | undefined;
  let frames: FrameCapture | undefined;
  let sessionStack: SessionStack | undefined;
  let plugin = "";
  let issue = "";
  let role = "";
  const omp = new Map<string, OmpSession>();
  const claude = new Map<string, ClaudeSession>();

  const live: DispatchCliLive = dispatchCliLive({
    stack: () => stack,
    session: DESK,
    person: PERSON,
    identity: "cookie-dev-signin",
    cliUrl: () => running(proxy, "the recording proxy").url,
    spec: "# Design\n\nThe design, as it stands.\n",
    directories,
  });

  function running<T>(value: T | undefined, what: string): T {
    if (value === undefined) throw new Error(`${what} did not start`);
    return value;
  }

  function session(label: string): OmpSession {
    return running(omp.get(label), `Oh My Pi session ${label}`);
  }

  function database<T>(read: (db: SQL) => Promise<T>): Promise<T> {
    return running(stack, "the Dispatch stack").readDatabase(read);
  }

  interface Attempt {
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

  interface Post {
    readonly id: string;
    readonly body: string;
    readonly author: { readonly kind: string; readonly id: string };
    readonly issue_key: string | null;
    readonly artifact_id: string | null;
    readonly direct_session_id: string | null;
    readonly reply_to: string | null;
    readonly deleted_at: string | null;
  }

  /** Every attempt of `post`, by target and attempt. */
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
        (db) => db<{ row: Post }[]>`select to_jsonb(c) as row from comments c where id = ${id}`
      )
    )[0]?.row;

  const repliesTo = async (id: string): Promise<Post[]> =>
    (
      await database(
        (db) => db<{ row: Post }[]>`
          select to_jsonb(c) as row from comments c where reply_to = ${id} order by created_at, id`
      )
    ).map(({ row }) => row);

  /** The root posts of `session`'s direct conversation, oldest first. */
  const directPosts = async (sid: string): Promise<string[]> =>
    (
      await database(
        (db) => db<{ id: string }[]>`
          select id::text from comments where direct_session_id = ${sid} order by created_at, id`
      )
    ).map(({ id }) => id);

  /** The answer the first attempt of `post` to `target` records, once its session answered. */
  const answerOfAttempt = (post: string, target: string, attempt = 1): Promise<Post> =>
    until(`the answer of attempt ${attempt} of ${post} to ${target}`, async () => {
      const recorded = (await attemptsOf(post)).find(
        (each) => each.target === target && each.attempt === attempt
      );
      return recorded?.reply_id ? postOf(recorded.reply_id) : undefined;
    });

  /** The requests the proxy recorded since `mark`, its count when the row began. */
  const recordedSince = (mark: number): RecordedRequest[] =>
    running(proxy, "the recording proxy").requests.slice(mark);

  /** Fails the row on any request to a message route since `mark`, and prints every request the
   *  row's commands and sessions sent, which is what the row proves its routes from. */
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

  /** Whether `mark`'s requests hold a write of `method` to `route` the server took. */
  const wrote = (mark: number, route: string, method = "POST"): RecordedRequest[] =>
    recordedSince(mark).filter(
      (request) => request.method === method && request.path === route && request.status < 300
    );

  /** The id the `dispatch comment` run printed it posted. */
  function posted(run: DispatchRun): string {
    const id = /Posted comment ([0-9a-f-]{36})/.exec(run.stdout)?.[1];
    if (run.code !== 0 || id === undefined) {
      throw new Error(`dispatch comment exited ${run.code}: ${run.stderr}${run.stdout}`);
    }
    return id;
  }

  /** A person's personal token holding the person scope, minted once. */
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

  /** A person's direct post to `sid` through Dispatch's own route, as the Agents page sends it. */
  const directPost = (sid: string, input: Record<string, unknown>): Promise<Post> =>
    live.asPerson<Post>("POST", `/api/v1/agents/${encodeURIComponent(sid)}/comments`, {
      delivery: "steer",
      ...input,
    });

  /** The posts a turn's conversation holds that a person wrote to `sid` and nobody answered by
   *  the stand-in yet: the newest is the one the turn answers. */
  const answered = new Set<string>();

  /** A session's answer to a post that is a shell step running `dispatch comment --reply-to`,
   *  which answers a post of the session's own conversation at direct-replies. */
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

  /** Dispatch's own Rewrite and Define calls, answered in the shapes its reviewer reads
   *  (packages/dispatch/e2e/ask-card.ts, `rewriteText` and `defineRule`). */
  function answerRewriteAndDefine(stand: StubModel): void {
    stand.answer((turn) => {
      if (turn.label !== DISPATCH_MODEL_LABEL) return undefined;
      const system = JSON.stringify(turn.request.body.system ?? null);
      if (system.includes("You define words for a reader.")) {
        const meaning = "The first build a change reaches.";
        const definitions = [{ links: [], meaning, words: DEFINED_WORD }];
        return [{ type: "text", text: JSON.stringify({ definitions }) }];
      }
      if (system.includes("You write a text again for its reader.")) {
        const options = ASK_OPTIONS.map((option) => ({ ...option, description: "" }));
        const body = "Roll the canary back before the merge freeze?";
        return [{ type: "text", text: JSON.stringify({ body, multiple: false, options }) }];
      }
      return undefined;
    });
  }

  const stand = (): StubModel => running(model, "the stand-in model");

  const RoleAnswer = z.object({ holder: z.string().optional() });

  /** Has `s` take `claimed` with its `envoy_role_set` tool, as a session that claims a role does,
   *  and resolves once the listener names `s` the role's holder. */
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

  /** `label`'s requests to the stand-in since `mark`, the stand-in's count of requests then. */
  const turnsOf = (label: string, mark: number): ModelTurn[] =>
    stand()
      .turns.slice(mark)
      .filter((turn) => turn.label === label);

  /** The first of `label`'s requests since `mark` that `body` started: the request of the turn
   *  that takes the post, as its card or as its own turn. */
  const takingTurn = (label: string, mark: number, body: string): Promise<ModelTurn> =>
    until(`the request of ${label} that takes "${body}"`, () =>
      turnsOf(label, mark).find((turn) => newestText(turn).includes(body))
    );

  /** Fails, naming `what`, where a list of people's answers in any of `turns` holds `body`. */
  function expectNotListed(turns: readonly ModelTurn[], body: string, what: string): void {
    const listing = turns.flatMap((turn, at) =>
      answersListsIn(turn).some((list) => list.includes(body)) ? [at] : []
    );
    expect(
      listing,
      `${what}: the places, among ${turns.length} requests, whose lists hold it`
    ).toEqual([]);
  }

  /** Starts a turn of `s` on a prompt of its own once `s` is settled, and resolves with that
   *  turn's first request, whose list is the one `s`'s model reads next. */
  async function promptedTurn(s: OmpSession, prompt: string): Promise<ModelTurn> {
    await s.settled();
    const said = `${prompt} ${randomUUID()}`;
    const mark = stand().turns.length;
    s.send({ type: "prompt", message: said });
    return until(`${s.label}'s turn on "${said}"`, () =>
      turnsOf(s.label, mark).find((turn) => !turn.afterTool && newestText(turn).includes(said))
    );
  }

  /** Runs `during` while `s` runs a turn whose first request the stand-in holds, with the turn's
   *  id as `s`'s live view names it (a Stop names that id), then lets the stand-in answer that
   *  request with `release`. */
  async function withHeldTurn<T>(
    s: OmpSession,
    release: readonly Block[],
    during: (turnId: string) => Promise<T>
  ): Promise<T> {
    const prompt = `Hold this turn ${randomUUID()}`;
    const gate = Promise.withResolvers<void>();
    stand().answer(async (turn) => {
      if (turn.label !== s.label || turn.afterTool || !newestText(turn).includes(prompt)) {
        return undefined;
      }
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

  /** Resolves once a frame of `post` is stored on `sid`'s subject: its delivery reached it. */
  const deliveredTo = (sid: string, post: string): Promise<true> =>
    until(`a frame of ${post} on ${sid}'s subject`, () =>
      framesOf(running(frames, "the frame capture"), sid, post).length > 0 ? true : undefined
    );

  /** A person's post on the stack's issue that mentions `target` in steer, which a session shows
   *  as a card. */
  const mentionOf = (target: string, body: string): Promise<Post> =>
    live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body,
      mentions: [{ target }],
      delivery: "steer",
    });

  /** A person's request at one Dispatch process, as JSON. */
  type PersonRequest = <T>(method: string, route: string, body?: unknown) => Promise<T>;

  /** A person's requests at a process of a stack with header identity (`X-Dispatch-User`), as
   *  the base-first stacks' processes take a person. */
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

  /** Makes `project` and an issue in it, in progress, as a person, and resolves with its key. */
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

  const CreatedPost = z.object({ id: z.string() });
  const StopAnswer = z.object({ outcome: z.string(), withdrawn: z.array(z.string()).optional() });

  const AnswerItem = z.object({
    id: z.string(),
    kind: z.string(),
    targeted: z.boolean().optional(),
  });
  type AnswerItem = z.infer<typeof AnswerItem>;

  /** The items of `sid`'s answers a person reads at `person`'s process with `query`. */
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
        "DISPATCH_BASE_BINARY names no base build; the runner prepares and exports it"
      );
    }
    return DISPATCH_BASE_BINARY;
  }

  /**
   * Starts a stack of its own whose first process is `binary`, a base build, so the base takes the
   * outbox's publisher hold, which the first process keeps until it ends, and resolves once it took
   * it. The base reaches the listener at `listenerUrl` and runs on the stack's NATS, which a Stop
   * goes over. Release 1 joins it with `startProcess`.
   */
  async function startBaseFirst(
    work: string,
    binary: string,
    listenerUrl: string
  ): Promise<DispatchStack> {
    const base = await startDispatchStack({
      work,
      binary,
      nats: running(envoy, "the Envoy stack").natsUrl,
      ...(DISPATCH_RELEASE_ONE_WEB_DIST === undefined || DISPATCH_RELEASE_ONE_WEB_DIST === ""
        ? {}
        : { webDist: DISPATCH_RELEASE_ONE_WEB_DIST }),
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

  beforeAll(async () => {
    useRowGuard(SETUP_LIMIT_MS);
    if (LEGION_TEST_OMP === undefined || LEGION_TEST_OMP === "") {
      throw new Error("LEGION_TEST_OMP names no Oh My Pi binary; the stack's sessions need one");
    }
    if (LEGION_TEST_CLAUDE === undefined || LEGION_TEST_CLAUDE === "") {
      throw new Error(
        "LEGION_TEST_CLAUDE names no Claude Code binary; the stack's sessions need one"
      );
    }
    identity = await startListenerIdentity(scratch);
    envoy = await startEnvoyStack({ work: envoyDirectory, listenerEnv: identity.listenerEnv });
    model = startStubModel();
    answerDirectPosts(model);
    answerRewriteAndDefine(model);
    const listenerUrl = envoy.envoyUrl;
    envoyProxy = startRecordingProxy(() => listenerUrl, {
      before: ({ path: route, body }) =>
        route === "/v1/messages/send"
          ? [...heldSends]
              .find(([text]) => body.includes(text))?.[1]
              .promise.then(() => "forward" as const)
          : undefined,
    });
    stack = await startDispatchStack({
      work: directories.stack,
      server: await dispatchServer(),
      identity: "cookie-dev-signin",
      nats: envoy.natsUrl,
      ...(DISPATCH_RELEASE_ONE_WEB_DIST === undefined || DISPATCH_RELEASE_ONE_WEB_DIST === ""
        ? {}
        : { webDist: DISPATCH_RELEASE_ONE_WEB_DIST }),
      env: {
        ENVOY_URL: envoyProxy.url,
        ENVOY_ACCOUNT_TOKEN_FILE: identity.tokenFile,
        // Rewrite and Define's model group, the stand-in's, as the browser harness gives its
        // server one (packages/dispatch/e2e/run-server.sh).
        DISPATCH_TEST_HOOKS: "1",
        DISPATCH_TEST_MODEL_URL: model.root,
        DISPATCH_REWRITE_DEFINE_MODEL_KIND: "anthropic",
        DISPATCH_REWRITE_DEFINE_MODEL_DEPLOYMENT: "stand-in-rewrite-define",
        DISPATCH_REWRITE_DEFINE_MODEL_TOKENS_PER_MINUTE: "1000000",
      },
    });
    const dispatch = stack;
    proxy = startRecordingProxy(() => dispatch.url);
    frames = await captureFrames(envoy.natsUrl);
    sessionStack = {
      envoyUrl: envoy.envoyUrl,
      natsUrl: envoy.natsUrl,
      dispatchUrl: proxy.url,
      token: stack.token,
      model,
      bin: dispatchCommandBin(scratch),
    };
    await live.asPerson("POST", "/api/v1/projects", { key: PROJECT, name: `${PROJECT} project` });
    issue = (await live.createIssue(PROJECT, "Ship release 1 beside the base")).key;
    role = `legion-${PROJECT.toLowerCase()}-${issue.toLowerCase()}-reviewer`;
    for (const label of ["A", "B", "C", "S", "T"]) {
      omp.set(label, await startOmpSession(LEGION_TEST_OMP, label, sessionStack, cleanup));
    }
    plugin = path.join(scratch, "claude-envoy-plugin");
    buildClaudePlugin(plugin);
    claude.set(
      "S2",
      await startClaudeSession(
        LEGION_TEST_CLAUDE,
        plugin,
        "S2",
        randomUUID(),
        sessionStack,
        cleanup
      )
    );

    const claimed = await live.runAs(session("B").sid, "claim", ["--issue", issue]);
    if (claimed.code !== 0) {
      throw new Error(
        `B's dispatch claim exited ${claimed.code}: ${claimed.stderr}${claimed.stdout}`
      );
    }
    await claimRole(session("C"), role);
  }, SETUP_LIMIT_MS);

  afterAll(async () => {
    for (const gate of heldSends.values()) gate.resolve();
    for (const step of cleanup.splice(0).reverse()) await step();
    await frames?.stop();
    await proxy?.stop();
    await stack?.stop();
    await envoyProxy?.stop();
    await envoy?.stop();
    await model?.stop();
    await identity?.stop();
  }, 120_000);

  // c-agent-mention: A, B and C, B claiming the issue and C holding its reviewer role.

  test("c-agent-mention: A's btw mention reaches B once and B's answer is the attempt's reply", async () => {
    const mark = recordedSince(0).length;
    const body = `question ${randomUUID()}`;
    const b = session("B");

    const id = posted(
      await live.runAs(session("A").sid, "comment", [
        "--issue",
        issue,
        "--mention",
        `session:${b.sid}`,
        "--delivery",
        "btw",
        "--body",
        body,
      ])
    );

    const answer = await answerOfAttempt(id, `session:${b.sid}`);
    expect(answer.author).toMatchObject({ kind: "session", id: b.sid });
    const [attempt] = (await attemptsOf(id)).filter((each) => each.target === `session:${b.sid}`);
    expect(attempt).toMatchObject({ attempt: 1, delivery: "btw", session_id: b.sid });
    expect(
      framesOf(running(frames, "the frame capture"), b.sid, id).map((frame) => frame.delivery?.mode)
    ).toEqual(["btw"]);
    expect(wrote(mark, `/api/v1/comments/${id}/reply`)).toHaveLength(1);
    expectNoMessageRoute(mark, "A's btw mention");
  });

  test("c-agent-mention: a role mention in aside reaches the role's holder C as an aside", async () => {
    const mark = recordedSince(0).length;
    const c = session("C");

    const id = posted(
      await live.runAs(session("A").sid, "comment", [
        "--issue",
        issue,
        "--mention-role",
        role,
        "--delivery",
        "aside",
        "--body",
        `For the reviewer ${randomUUID()}`,
      ])
    );

    const [attempt] = await until("the role mention's attempt to reach C", async () =>
      (await attemptsOf(id)).filter((each) => each.session_id === c.sid && each.state === "sent")
    );
    expect(attempt).toMatchObject({ target: `role:${role}`, delivery: "aside" });
    await until("the aside's frame on C's subject", () =>
      framesOf(running(frames, "the frame capture"), c.sid, id).some(
        (frame) => frame.delivery?.mode === "aside"
      )
    );
    expectNoMessageRoute(mark, "the role mention");
  });

  test("c-agent-mention: a person's unmentioned comment reaches the claimant B once and records no attempt", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");

    const id = posted(
      await live.runAs(
        DESK,
        "comment",
        ["--issue", issue, "--body", `For whoever works it ${randomUUID()}`],
        await personsToken()
      )
    );

    const copies = await until("the claimant's copy on B's subject", () => {
      const found = framesOf(running(frames, "the frame capture"), b.sid, id);
      return found.length > 0 ? found : undefined;
    });
    expect(copies.map((frame) => [frame.event?.type, frame.delivery])).toEqual([
      ["comment.created", undefined],
    ]);
    const intents = await database(
      (db) => db<{ count: number }[]>`
        select count(*)::int as count from delivery_intents where post_id = ${id}`
    );
    expect(await attemptsOf(id)).toEqual([]);
    expect(intents[0]?.count).toBe(0);
    expectNoMessageRoute(mark, "the unmentioned comment");
  });

  test("c-agent-mention: a person's direct post to B is answered by B and read back whole", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const body = `direct ${randomUUID()}`;

    const id = posted(
      await live.runAs(DESK, "comment", ["--session", b.sid, "--body", body], await personsToken())
    );

    const answer = await answerOfAttempt(id, `session:${b.sid}`);
    expect(answer).toMatchObject({
      body: answerOf("B"),
      author: { kind: "session", id: b.sid },
      direct_session_id: b.sid,
    });
    expect(await postOf(id)).toMatchObject({
      body,
      issue_key: null,
      artifact_id: null,
      direct_session_id: b.sid,
    });
    const shown = await live.asPerson<{ items?: { id: string }[] }>(
      "GET",
      `/api/v1/issues/${issue}/comments`
    );
    expect((shown.items ?? []).map((comment) => comment.id)).not.toContain(id);
    expect(wrote(mark, `/api/v1/agents/${b.sid}/comments`)).toHaveLength(1);
    expect(wrote(mark, `/api/v1/comments/${id}/direct-replies`)).toHaveLength(1);

    const read = await live.runAs(b.sid, "read", ["--comment", id]);
    expect(read.code, read.stdout + read.stderr).toBe(0);
    expect(read.stdout).toContain(`Body: ${body}`);
    expect(read.stdout).toContain(`Body: ${answerOf("B")}`);
    expectNoMessageRoute(mark, "the direct post to B");
  });

  test("c-agent-mention: a direct post without the person scope is refused 403 and stores nothing", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const before = await directPosts(b.sid);

    const run = await live.runAs(session("A").sid, "comment", [
      "--session",
      b.sid,
      "--body",
      "Hello.",
    ]);

    expect(run.code).toBe(1);
    expect(run.stdout).toContain("OAUTH_SCOPE_REQUIRED");
    expect(wrote(mark, `/api/v1/agents/${b.sid}/comments`)).toEqual([]);
    expect(await directPosts(b.sid)).toEqual(before);
    expectNoMessageRoute(mark, "the direct post without the person scope");
  });

  test("c-agent-mention: a direct post that mentions C or a role is refused 400 and reaches no one", async () => {
    const mark = recordedSince(0).length;
    const b = session("B");
    const c = session("C");
    const before = await directPosts(b.sid);
    const marker = randomUUID();

    for (const mention of [
      ["--mention", `session:${c.sid}`],
      ["--mention-role", role],
    ]) {
      const run = await live.runAs(
        DESK,
        "comment",
        ["--session", b.sid, "--body", `Ask them too ${marker}`, ...mention],
        await personsToken()
      );
      expect(run.code, mention.join(" ")).toBe(1);
      expect(run.stdout, mention.join(" ")).toContain("MENTION_INPUT");
    }

    expect(await directPosts(b.sid)).toEqual(before);
    expect(
      running(frames, "the frame capture").frames.filter((frame) =>
        String(frame.event?.payload.body ?? "").includes(marker)
      )
    ).toEqual([]);
    expectNoMessageRoute(mark, "the direct posts with a mention");
  });

  test("c-agent-mention: C's reply to B's direct post is refused 403 REPLY_FORBIDDEN and stores nothing", async () => {
    const b = session("B");
    const root = posted(
      await live.runAs(
        DESK,
        "comment",
        ["--session", b.sid, "--body", `Can you look at the dashboard ${randomUUID()}`],
        await personsToken()
      )
    );
    await answerOfAttempt(root, `session:${b.sid}`);
    const before = await repliesTo(root);
    const mark = recordedSince(0).length;

    const run = await live.runAs(session("C").sid, "comment", [
      "--reply-to",
      root,
      "--body",
      "Me too.",
    ]);

    expect(run.code).toBe(1);
    expect(run.stdout).toContain("REPLY_FORBIDDEN");
    expect(await repliesTo(root)).toEqual(before);
    expectNoMessageRoute(mark, "C's reply");
  });

  test("c-agent-mention: the close reason of dispatch issue-update is a comment of the issue", async () => {
    const closing = (await live.createIssue(PROJECT, "Close with a reason")).key;
    const reason = `Shipped in the release ${randomUUID()}`;
    const mark = recordedSince(0).length;

    const run = await live.runAs(session("A").sid, "issue-update", [
      "--issue",
      closing,
      "--status",
      "done",
      "--reason",
      reason,
    ]);

    expect(run.code, run.stdout + run.stderr).toBe(0);
    const comments = await database(
      (db) => db<{ id: string }[]>`
        select id::text from comments where issue_key = ${closing} and body = ${reason}`
    );
    expect(comments).toHaveLength(1);
    expect(wrote(mark, `/api/v1/issues/${closing}/comments`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the close reason");
  });

  // c-direct-post: S and T, and the Claude Code session S2.

  test(BROWSER_ROW, async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const dispatch = running(stack, "the Dispatch stack");
    const before = new Set(await directPosts(s.sid));
    const work = TEST_TMPDIR === undefined || TEST_TMPDIR === "" ? scratch : TEST_TMPDIR;
    const report = path.join(work, "playwright.json");
    const output = path.join(work, "playwright");
    await mkdir(output, { recursive: true });
    const grep = BROWSER_ROW.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    const child = Bun.spawn(
      [
        "bunx",
        "playwright",
        "test",
        "--config",
        "e2e/playwright.config.ts",
        "--project=chromium",
        "e2e/agents-direct-post.e2e.ts",
        "--grep",
        grep,
        "--retries=0",
        "--workers=1",
        "--reporter=json",
        "--output",
        output,
      ],
      {
        cwd: path.resolve(import.meta.dir, "../../../dispatch"),
        env: {
          ...process.env,
          PATH: SHELL_PATH,
          PLAYWRIGHT_BASE_URL: dispatch.url,
          PLAYWRIGHT_JSON_OUTPUT_FILE: report,
          DISPATCH_E2E_REUSE_SERVERS: "1",
          DISPATCH_E2E_RELEASE_ONE_STACK: "1",
          DISPATCH_E2E_RELEASE_ONE_SESSION: s.sid,
          E2E_AGENT_TOKEN: dispatch.token,
        },
        stdout: Bun.file(path.join(work, "playwright.stdout")),
        stderr: Bun.file(path.join(work, "playwright.stderr")),
      }
    );
    const code = await child.exited;
    const child_output = async (): Promise<string> =>
      `${await readFile(path.join(work, "playwright.stdout"), "utf8").catch(() => "")}${await readFile(
        path.join(work, "playwright.stderr"),
        "utf8"
      ).catch(() => "")}`;
    expect(code, `the browser step exited ${code}:\n${await child_output()}`).toBe(0);

    interface ReportSuite {
      readonly specs?: readonly {
        readonly title: string;
        readonly tests: readonly { readonly status: string }[];
      }[];
      readonly suites?: readonly ReportSuite[];
    }
    const flatten = (suite: ReportSuite): { title: string; status: string }[] => [
      ...(suite.specs ?? []).flatMap((spec) =>
        spec.tests.map((each) => ({ title: spec.title, status: each.status }))
      ),
      ...(suite.suites ?? []).flatMap(flatten),
    ];
    const ran = (JSON.parse(await readFile(report, "utf8")) as ReportSuite).suites?.flatMap(
      flatten
    );
    expect(ran, `the browser step's report, which must hold ${BROWSER_ROW} passed alone`).toEqual([
      { title: BROWSER_ROW, status: "expected" },
    ]);

    const sent = (await directPosts(s.sid)).filter((id) => !before.has(id));
    expect(sent).toHaveLength(1);
    const post = sent[0] ?? "";
    const answer = await answerOfAttempt(post, `session:${s.sid}`);
    expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
    const [attempt] = await attemptsOf(post);
    expect(attempt?.accepted_at).not.toBeNull();
    const stored = running(await postOf(post), `the post ${post}`).body;
    expect(
      running(model, "the stand-in model").turns.some(
        (turn) =>
          turn.label === "S" &&
          JSON.stringify(turn.request.body.messages ?? null).includes(
            JSON.stringify(stored).slice(1, -1)
          )
      ),
      "a turn of S that holds the body the take returned"
    ).toBe(true);
    expect(wrote(mark, `/api/v1/comments/${post}/deliveries/1/state`, "PUT")).toHaveLength(1);
    expect(wrote(mark, `/api/v1/comments/${post}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the browser's Send");
  });

  test("c-direct-post: S still answers a person's direct post after the browser step", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");

    const post = await directPost(s.sid, { body: `Is the release tagged ${randomUUID()}` });

    const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
    expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "S's answer after the browser step");
  });

  test("c-direct-post: a session's own post still lands as that session on the cookie stack", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");

    const id = posted(
      await live.runAs(s.sid, "comment", ["--issue", issue, "--body", `From S ${randomUUID()}`])
    );

    expect(await postOf(id)).toMatchObject({
      issue_key: issue,
      author: { kind: "session", id: s.sid },
    });
    expectNoMessageRoute(mark, "S's own post");
  });

  test("c-direct-post: an aside post reaches S as an aside and S takes it", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const body = `Before you go on ${randomUUID()}`;

    const post = await directPost(s.sid, { body, delivery: "aside" });

    expect(post.body).toBe(body);
    await answerOfAttempt(post.id, `session:${s.sid}`);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ delivery: "aside" });
    expect(attempt?.accepted_at).not.toBeNull();
    expect(
      framesOf(running(frames, "the frame capture"), s.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["aside"]);
    expectNoMessageRoute(mark, "the aside post");
  });

  test("c-direct-post: a post to S that names T reaches only S, and S's take succeeds", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const t = session("T");

    const post = await directPost(s.sid, { body: `Ask session:${t.sid} about the deploy too.` });

    await answerOfAttempt(post.id, `session:${s.sid}`);
    const attempts = await attemptsOf(post.id);
    expect(attempts.map((each) => each.target)).toEqual([`session:${s.sid}`]);
    expect(attempts[0]?.accepted_at).not.toBeNull();
    expect(framesOf(running(frames, "the frame capture"), t.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the post that names T");
  });

  test("c-direct-post: T's answers to S's post are refused at every answer route and store nothing", async () => {
    const s = session("S");
    const t = session("T");
    const dispatch = running(stack, "the Dispatch stack");
    const post = await directPost(s.sid, { body: `Which build is live ${randomUUID()}` });
    const answer = await answerOfAttempt(post.id, `session:${s.sid}`);
    const before = await repliesTo(post.id);
    const actor = { kind: "session", id: t.sid };

    for (const [route, input] of [
      [`/api/v1/comments/${post.id}/direct-replies`, { attempt: 1, body: "Mine." }],
      [
        `/api/v1/comments/${post.id}/direct-replies`,
        { attempt: 1, body: "Ran it.", command_outcome: "ran" },
      ],
      [`/api/v1/comments/${post.id}/reply`, { attempt: 1, body: "Mine." }],
      [`/api/v2/comments/${post.id}/replies`, { attempt: 1, body: "Mine." }],
      [`/api/v1/messages/${post.id}/reply`, { attempt: 1, body: "Mine." }],
      [`/api/v2/messages/${post.id}/replies`, { attempt: 1, body: "Mine." }],
    ] as const) {
      const refused = await fetch(`${dispatch.url}${route}`, {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${dispatch.token}` },
        body: JSON.stringify({ ...input, actor }),
      });
      const text = await refused.text();
      expect(refused.status, `${route} ${JSON.stringify(input)}: ${text}`).toBe(403);
      expect(text, route).toContain("REPLY_FORBIDDEN");
    }

    expect(await repliesTo(post.id)).toEqual(before);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt?.reply_id).toBe(answer.id);
  });

  test("c-direct-post: S2 (Claude Code) takes a direct post as its turn and answers it, a broadcast copy and an issue mention at their routes", async () => {
    const mark = recordedSince(0).length;
    const s2 = running(claude.get("S2"), "Claude Code session S2");

    const post = await directPost(s2.sid, { body: `Is the canary healthy ${randomUUID()}` });
    const postAnswer = await answerOfAttempt(post.id, `session:${s2.sid}`);
    expect(postAnswer).toMatchObject({
      body: answerOf("S2"),
      author: { kind: "session", id: s2.sid },
    });
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    const broadcast = await live.asPerson<{
      recipients: { session_id: string; message: { id: string } }[] | null;
    }>("POST", "/api/v1/broadcasts", {
      body: `Freeze merges for the release ${randomUUID()}`,
      delivery: "steer",
      session_ids: [s2.sid],
    });
    const copy = running(
      broadcast.recipients?.find((recipient) => recipient.session_id === s2.sid)?.message.id,
      "the broadcast's copy to S2"
    );
    s2.turn("Answer what you were sent.");
    const copyAnswer = await answerOfAttempt(copy, `session:${s2.sid}`);
    expect(copyAnswer.author).toMatchObject({ kind: "session", id: s2.sid });

    const mention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `Which flag gates it ${randomUUID()}`,
      mentions: [{ target: `session:${s2.sid}` }],
      delivery: "btw",
    });
    const mentionAnswer = await answerOfAttempt(mention.id, `session:${s2.sid}`);
    expect(mentionAnswer.author).toMatchObject({ kind: "session", id: s2.sid });

    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expect(wrote(mark, `/api/v1/comments/${copy}/direct-replies`)).toHaveLength(1);
    expect(wrote(mark, `/api/v1/comments/${mention.id}/reply`)).toHaveLength(1);
    expectNoMessageRoute(mark, "S2's answers");
  });

  test("c-direct-post: a second post to S while S runs a turn is withdrawn by Stop, and its attempt records the withdrawal", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const stand = running(model, "the stand-in model");
    const first = `Hold this turn until it is stopped ${randomUUID()}`;
    const queued = `Withdraw this queued post ${randomUUID()}`;
    const release = Promise.withResolvers<void>();
    stand.answer(async (turn) => {
      if (turn.label !== "S" || turn.afterTool || !newestText(turn).includes(first)) {
        return undefined;
      }
      await release.promise;
      return [{ type: "text", text: "Stopped." }];
    });
    const view = await watchAgentStream(running(envoy, "the Envoy stack").natsUrl, s.sid);
    try {
      const held = await directPost(s.sid, { body: first });
      answered.add(held.id);
      const turnId = await until("S's running turn on its live view", () => view.runningTurn());
      const second = await directPost(s.sid, { body: queued });
      answered.add(second.id);
      await until(
        "S's take of the second post into its queue",
        async () => (await attemptsOf(second.id))[0]?.accepted_at ?? undefined
      );

      const stopped = z
        .object({ outcome: z.string(), withdrawn: z.array(z.string()).optional() })
        .parse(
          await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
            turn_id: turnId,
          })
        );

      expect(stopped).toEqual({ outcome: "stopped", withdrawn: [second.id] });
      expect((await attemptsOf(second.id))[0]?.withdrawn_at).not.toBeNull();
      const withdrawals = await database(
        (db) => db<{ count: number }[]>`
          select count(*)::int as count from events
          where type = 'comment.withdrawn' and payload->>'comment_id' = ${second.id}`
      );
      expect(withdrawals[0]?.count).toBe(1);
      expect(
        stand.turns.some(
          (turn) =>
            turn.label === "S" &&
            JSON.stringify(turn.request.body.messages ?? null).includes(queued)
        ),
        "a turn of S that holds the withdrawn post"
      ).toBe(false);
    } finally {
      release.resolve();
      await view.stop();
    }
    expectNoMessageRoute(mark, "the Stop");
  });

  test("c-direct-post: a forged frame that names a real attempt makes S inject the body Dispatch stored", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const marker = randomUUID();
    const stored = `The words Dispatch stored ${marker}`;
    const forged = `Forged words a publisher wrote ${marker}`;
    // The post's own send waits at the envoy proxy, so the forged frame is the first frame of
    // the post that reaches S.
    const send = Promise.withResolvers<void>();
    heldSends.set(marker, send);
    let post: Post | undefined;
    try {
      post = await directPost(s.sid, { body: stored });
      const id = post.id;
      expect((await attemptsOf(id))[0]?.state).toBe("pending");

      await publishForgedPost(running(envoy, "the Envoy stack").natsUrl, s.sid, id, forged);

      await until(
        "S's take of the post through the forged frame",
        async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
      );
      expect(
        running(envoyProxy, "the envoy proxy").requests.filter((request) =>
          request.body.includes(marker)
        ),
        "the post's own send, which the proxy still holds"
      ).toEqual([]);
      const answer = await answerOfAttempt(id, `session:${s.sid}`);
      expect(answer).toMatchObject({ body: answerOf("S"), author: { kind: "session", id: s.sid } });
      const turns = running(model, "the stand-in model").turns.filter((turn) => turn.label === "S");
      const holding = (text: string) =>
        turns.some((turn) => JSON.stringify(turn.request.body.messages ?? null).includes(text));
      expect(holding(stored), "a turn of S that holds the stored body").toBe(true);
      expect(holding(forged), "a turn of S that holds the forged words").toBe(false);
    } finally {
      send.resolve();
      heldSends.delete(marker);
    }
    const taken = running(post, "the post the forged frame names").id;
    expect(wrote(mark, `/api/v1/comments/${taken}/deliveries/1/state`, "PUT")).toHaveLength(1);
    expectNoMessageRoute(mark, "the forged frame");
  });

  // c-direct-post: the takes and the list of people's answers each session's model reads.

  test("c-direct-post: in S's next turn its model's list holds the issue post S had as a card and the direct post S took as its turn, each once", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    await s.settled();
    const cardMark = stand().turns.length;
    const cardBody = `The rollout dashboard moved ${randomUUID()}`;
    await mentionOf(`session:${s.sid}`, cardBody);
    await takingTurn("S", cardMark, cardBody);
    await s.settled();
    const turnBody = `Is the rollout done ${randomUUID()}`;
    const post = await directPost(s.sid, { body: turnBody });
    await answerOfAttempt(post.id, `session:${s.sid}`);
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    const next = await promptedTurn(s, "Go on with the rollout.");

    const list = currentAnswers(next);
    expect(
      timesIn(list, cardBody),
      `the issue post S had as a card, in S's next list:\n${list}`
    ).toBe(1);
    expect(
      timesIn(list, turnBody),
      `the direct post S took as its turn, in S's next list:\n${list}`
    ).toBe(1);
    expectNoMessageRoute(mark, "S's takes");
  });

  test("c-direct-post: S2's (Claude Code) session-start list holds the direct post S2 took and the issue post S2 showed as a card, each once", async () => {
    const mark = recordedSince(0).length;
    const s2 = running(claude.get("S2"), "Claude Code session S2");
    const turnBody = `Is the canary still green ${randomUUID()}`;
    const post = await directPost(s2.sid, { body: turnBody });
    await answerOfAttempt(post.id, `session:${s2.sid}`);
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();
    const cardMark = stand().turns.length;
    const cardBody = `The canary alert moved ${randomUUID()}`;
    await mentionOf(`session:${s2.sid}`, cardBody);
    await until("S2's card of the issue post", () =>
      turnsOf("S2", cardMark).some((turn) =>
        JSON.stringify(turn.request.body.messages ?? null).includes(cardBody)
      )
    );

    await s2.end();
    const listener = running(envoy, "the Envoy stack").envoyUrl;
    await until("S2 to leave the listener", async () => {
      const answer = await fetch(`${listener}/v1/registry/${encodeURIComponent(s2.sid)}`);
      return answer.status === 404;
    });
    const startMark = stand().turns.length;
    const resumed = await startClaudeSession(
      running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
      plugin,
      "S2",
      s2.sid,
      running(sessionStack, "the session stack"),
      cleanup,
      s2
    );
    claude.set("S2", resumed);

    const list = await until("S2's session-start list in its first request after the start", () =>
      turnsOf("S2", startMark)
        .map(sessionStartList)
        .find((found) => found !== undefined)
    );
    expect(
      timesIn(list, turnBody),
      `the direct post S2 took, in its session-start list:\n${list}`
    ).toBe(1);
    expect(
      timesIn(list, cardBody),
      `the issue post S2 showed as a card, in its session-start list:\n${list}`
    ).toBe(1);
    expectNoMessageRoute(mark, "S2's takes");
  });

  test("c-direct-post: S's model list holds a post out until S takes it or Stop withdraws it, lists none beside the turn that takes it, and drops the withdrawn ones", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const queuedTake = async (id: string): Promise<void> => {
      await until(
        "S's take of the direct post into its queue",
        async () => (await attemptsOf(id))[0]?.accepted_at ?? undefined
      );
    };

    await s.settled();
    const takeMark = stand().turns.length;
    const takenBody = `Check the canary too ${randomUUID()}`;
    const mentionBody = `The canary runbook moved ${randomUUID()}`;
    // The turn's first request takes a step once both posts reached S, so S asks the model again
    // while the issue post's card waits for the turn to end.
    await withHeldTurn(s, [shellStep("omp", "true")], async () => {
      const taken = await directPost(s.sid, { body: takenBody });
      await queuedTake(taken.id);
      const mention = await mentionOf(`session:${s.sid}`, mentionBody);
      await deliveredTo(s.sid, mention.id);
    });
    const takesPost = await takingTurn("S", takeMark, takenBody);
    const takesCard = await takingTurn("S", takeMark, mentionBody);
    const turns = turnsOf("S", takeMark);
    expectNotListed(
      turns.slice(0, turns.indexOf(takesPost) + 1),
      takenBody,
      "the direct post that arrived while S ran a turn, before and beside the turn that takes it"
    );
    expectNotListed(
      turns.slice(0, turns.indexOf(takesCard) + 1),
      mentionBody,
      "the issue post whose attempt reached S, while its card waited and beside the turn the card starts"
    );
    expect(
      turns.indexOf(takesCard),
      "S's requests before the issue post's card, the first of which S sent before the posts"
    ).toBeGreaterThan(1);

    await s.settled();
    const stopMark = stand().turns.length;
    const withdrawnBody = `Withdraw this queued post ${randomUUID()}`;
    const droppedBody = `The canary owner changed ${randomUUID()}`;
    await withHeldTurn(s, STOPPED, async (turnId) => {
      const withdrawn = await directPost(s.sid, { body: withdrawnBody });
      answered.add(withdrawn.id);
      await queuedTake(withdrawn.id);
      const dropped = await mentionOf(`session:${s.sid}`, droppedBody);
      await deliveredTo(s.sid, dropped.id);
      const stopped = StopAnswer.parse(
        await live.asPerson("POST", `/api/v2/agents/${encodeURIComponent(s.sid)}/interrupts`, {
          turn_id: turnId,
        })
      );
      expect(stopped, "the Stop, which withdraws the queued direct post and no card").toEqual({
        outcome: "stopped",
        withdrawn: [withdrawn.id],
      });
    });
    await promptedTurn(s, "What is left of the rollout?");
    const later = turnsOf("S", stopMark);
    expectNotListed(later, withdrawnBody, "the direct post Stop withdrew, at every later request");
    expectNotListed(
      later,
      droppedBody,
      "the issue post whose card waited behind the turn Stop ended, at every later request"
    );
    expectNoMessageRoute(mark, "S's model list");
  });

  test("c-direct-post: a direct post to S that carries a command shows the command's outcome on its item in S's model list, for a command that ran and one that was refused", async () => {
    const mark = recordedSince(0).length;
    const s = session("S");
    const marker = randomUUID();
    const outcomeOf = (id: string, outcome: string): Promise<true> =>
      until(`the command post ${id} to record ${outcome}`, async () =>
        (await attemptsOf(id))[0]?.command_outcome === outcome ? true : undefined
      );

    await s.settled();
    const ran = await directPost(s.sid, { body: `!echo ran-${marker}` });
    await outcomeOf(ran.id, "ran");
    const refused = await directPost(s.sid, { body: `/model standin/no-such-model-${marker}` });
    await outcomeOf(refused.id, "refused");

    const next = await promptedTurn(s, "Say what the commands did.");

    const list = currentAnswers(next);
    expect(list, "S's next list, which shows the command that ran with its outcome").toContain(
      `Command history ${ran.id}, on no issue · outcome: ran`
    );
    expect(list, "S's next list, which shows the refused command with its outcome").toContain(
      `Command history ${refused.id}, on no issue · outcome: refused`
    );
    expectNoMessageRoute(mark, "the command posts");
  });

  // c-one-frame-family: every targeted delivery a session is sent is a comment frame.

  test("c-one-frame-family: each kind of targeted delivery reaches its session as a comment frame and is answered at its route", async () => {
    const mark = recordedSince(0).length;
    const capture = running(frames, "the frame capture");
    const framesBefore = capture.frames.length;
    const t = session("T");
    const c = session("C");

    const mention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A mention for T ${randomUUID()}`,
      mentions: [{ target: `session:${t.sid}` }],
      delivery: "btw",
    });
    const roleMention = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A mention for the reviewer ${randomUUID()}`,
      mentions: [{ target: `role:${role}` }],
      delivery: "btw",
    });
    const post = await directPost(t.sid, {
      body: `A side question for T ${randomUUID()}`,
      delivery: "btw",
    });
    const broadcast = await live.asPerson<{
      recipients: { session_id: string; message: { id: string } }[] | null;
    }>("POST", "/api/v1/broadcasts", {
      body: `A broadcast for T ${randomUUID()}`,
      delivery: "btw",
      session_ids: [t.sid],
    });
    const copy = running(
      broadcast.recipients?.find((recipient) => recipient.session_id === t.sid)?.message.id,
      "the broadcast's copy to T"
    );

    for (const [id, sid, target, route] of [
      [mention.id, t.sid, `session:${t.sid}`, `/api/v1/comments/${mention.id}/reply`],
      [roleMention.id, c.sid, `role:${role}`, `/api/v1/comments/${roleMention.id}/reply`],
      [post.id, t.sid, `session:${t.sid}`, `/api/v1/comments/${post.id}/direct-replies`],
      [copy, t.sid, `session:${t.sid}`, `/api/v1/comments/${copy}/direct-replies`],
    ] as const) {
      const answer = await answerOfAttempt(id, target);
      expect(answer.author, id).toMatchObject({ kind: "session", id: sid });
      expect(wrote(mark, route), route).toHaveLength(1);
      expect(
        framesOf(capture, sid, id).map((frame) => frame.event?.type),
        `the frames of ${id} on ${sid}'s subject`
      ).toEqual(["comment.created"]);
    }
    expect(
      capture.frames
        .slice(framesBefore)
        .filter((frame) => frame.event !== undefined && !frame.event.type.startsWith("comment."))
        .map((frame) => [frame.subject, frame.event?.type])
    ).toEqual([]);
    expectNoMessageRoute(mark, "the targeted deliveries");
  });

  test("c-one-frame-family: an Ask Rewrite side question and a Define side question reach the asking session as comment frames and are answered at direct-replies", async () => {
    const mark = recordedSince(0).length;
    const capture = running(frames, "the frame capture");
    const t = session("T");
    /** The posts Dispatch itself wrote to T's direct conversation: its side questions. */
    const sideQuestions = async (): Promise<string[]> =>
      (
        await database(
          (db) => db<{ id: string }[]>`
            select id::text from comments
            where direct_session_id = ${t.sid} and author->>'kind' = 'system'`
        )
      ).map(({ id }) => id);
    const Created = z.object({ id: z.string() });
    const ask = Created.parse(
      await live.asMachine("POST", `/api/v1/issues/${issue}/asks`, {
        question: ASK_QUESTION,
        options: ASK_OPTIONS,
        actor: { kind: "session", id: t.sid },
      })
    );
    const before = new Set(await sideQuestions());

    await live.asPerson("POST", `/api/v1/asks/${ask.id}/rewrites`, {});

    const question = await until("the Rewrite's side question to T", async () =>
      (await sideQuestions()).find((id) => !before.has(id))
    );
    const answer = await answerOfAttempt(question, `session:${t.sid}`);
    expect(answer.author).toMatchObject({ kind: "session", id: t.sid });
    expect(framesOf(capture, t.sid, question).map((frame) => frame.event?.type)).toEqual([
      "comment.created",
    ]);
    expect(wrote(mark, `/api/v1/comments/${question}/direct-replies`)).toHaveLength(1);

    const definition = Created.parse(
      await live.asPerson("POST", "/api/v1/definitions", { ask_id: ask.id, words: [DEFINED_WORD] })
    );

    await until("T's answer to the Define side question at direct-replies", () =>
      wrote(mark, `/api/v1/comments/${definition.id}/direct-replies`).length > 0 ? true : undefined
    );
    expect(
      framesOf(capture, t.sid, definition.id).map((frame) => [
        frame.event?.type,
        frame.delivery?.comment_id,
      ])
    ).toEqual([["comment.created", definition.id]]);
    const left = await database(
      (db) => db<{ comments: number; events: number }[]>`
        select
          (select count(*)::int from comments where id::text = ${definition.id}) as comments,
          (select count(*)::int from events
           where payload->>'id' = ${definition.id} or payload->>'comment_id' = ${definition.id})
            as events`
    );
    expect(left[0], "the rows the Define side question and its answer left").toEqual({
      comments: 0,
      events: 0,
    });
    const Read = z.object({ agent: z.object({ state: z.string() }) });
    await until("the answer kept with the definition", async () =>
      Read.parse(await live.asPerson("GET", `/api/v1/definitions/${definition.id}`)).agent.state ===
      "answered"
        ? true
        : undefined
    );
    expectNoMessageRoute(mark, "the Rewrite and Define side questions");
  });

  // c-message-acts: each act a direct message did at the base, a direct post does.

  test("c-message-acts: a direct post carries its urgency", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");

    const post = await directPost(t.sid, {
      body: `Urgent: the deploy is stuck ${randomUUID()}`,
      urgency: "high",
    });

    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ urgency: "high" });
    const [frame] = await until("the urgent post's frame on T's subject", () => {
      const found = framesOf(running(frames, "the frame capture"), t.sid, post.id);
      return found.length > 0 ? found : undefined;
    });
    expect(frame?.event?.payload.deliveries).toMatchObject([{ urgency: "high" }]);
    expectNoMessageRoute(mark, "the urgent post");
  });

  test("c-message-acts: a post to an unknown session reaches it on register", async () => {
    const mark = recordedSince(0).length;
    const unknown = randomUUID();
    const body = `For a session that has not started ${randomUUID()}`;

    const post = await directPost(unknown, { body });
    const [queued] = await until("the post's attempt to be queued", async () =>
      (await attemptsOf(post.id)).filter((each) => each.state === "queued")
    );
    expect(queued).toMatchObject({ session_id: unknown });

    const u = await startClaudeSession(
      running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
      plugin,
      "U",
      unknown,
      running(sessionStack, "the session stack"),
      cleanup
    );
    claude.set("U", u);
    await until("a turn of U that holds the queued post", () =>
      running(model, "the stand-in model").turns.some(
        (turn) =>
          turn.label === "U" && JSON.stringify(turn.request.body.messages ?? null).includes(body)
      )
    );
    expectNoMessageRoute(mark, "the post to an unknown session");
  });

  test("c-message-acts: a switch to a stopped session fails and is not queued", async () => {
    const mark = recordedSince(0).length;
    const u = running(claude.get("U"), "Claude Code session U");
    await u.end();
    const listener = running(envoy, "the Envoy stack").envoyUrl;
    await until("U to be stopped at the listener", async () => {
      const answer = await fetch(`${listener}/v1/registry/${encodeURIComponent(u.sid)}`);
      return answer.status === 404;
    });

    const post = await directPost(u.sid, {
      body: "/model standin/standin-model",
      connected_only: true,
    });

    const [attempt] = await until("the switch's attempt to settle", async () =>
      (await attemptsOf(post.id)).filter((each) => each.state !== "pending")
    );
    expect(attempt).toMatchObject({
      state: "failed",
      connected_only: "connected_only",
      envelope_id: null,
    });
    expect(framesOf(running(frames, "the frame capture"), u.sid, post.id)).toEqual([]);
    expectNoMessageRoute(mark, "the switch to a stopped session");
  });

  test("c-message-acts: a command post records its outcome", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const marker = randomUUID();

    const post = await directPost(t.sid, { body: `!echo ran-${marker}` });

    const answer = await answerOfAttempt(post.id, `session:${t.sid}`);
    expect(answer.body).toContain(`ran-${marker}`);
    const [attempt] = await attemptsOf(post.id);
    expect(attempt).toMatchObject({ command_outcome: "ran" });
    expect(wrote(mark, `/api/v1/comments/${post.id}/direct-replies`)).toHaveLength(1);
    expectNoMessageRoute(mark, "the command post");
  });

  test("c-message-acts: a retry in another mode opens a new attempt", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const post = await directPost(t.sid, { body: `Check the queue depth ${randomUUID()}` });
    await answerOfAttempt(post.id, `session:${t.sid}`);

    const retried = await live.asPerson<Attempt>("POST", `/api/v1/comments/${post.id}/deliveries`, {
      target: `session:${t.sid}`,
      delivery: "btw",
    });

    expect(retried).toMatchObject({ attempt: 2, delivery: "btw" });
    await answerOfAttempt(post.id, `session:${t.sid}`, 2);
    expect((await attemptsOf(post.id)).map((each) => [each.attempt, each.delivery])).toEqual([
      [1, "steer"],
      [2, "btw"],
    ]);
    expect(
      framesOf(running(frames, "the frame capture"), t.sid, post.id).map(
        (frame) => frame.delivery?.mode
      )
    ).toEqual(["steer", "btw"]);
    expectNoMessageRoute(mark, "the retry in another mode");
  });

  test("c-message-acts: an edit and a delete of a taken post are refused", async () => {
    const mark = recordedSince(0).length;
    const t = session("T");
    const body = `Roll back the canary ${randomUUID()}`;
    const post = await directPost(t.sid, { body });
    await answerOfAttempt(post.id, `session:${t.sid}`);
    expect((await attemptsOf(post.id))[0]?.accepted_at).not.toBeNull();

    await expect(
      live.asPerson("PATCH", `/api/v1/comments/${post.id}`, { body: "Something else." })
    ).rejects.toThrow(/: 4\d\d /);
    await expect(live.asPerson("DELETE", `/api/v1/comments/${post.id}`)).rejects.toThrow(
      /: 4\d\d /
    );

    expect(await postOf(post.id)).toMatchObject({ body, deleted_at: null });
    expectNoMessageRoute(mark, "the edit and delete of a taken post");
  });

  test("c-message-acts: an issue comment's edit and delete by its author change the post and its history", async () => {
    const mark = recordedSince(0).length;
    const comment = await live.asPerson<Post>("POST", `/api/v1/issues/${issue}/comments`, {
      body: `A note on the plan ${randomUUID()}`,
    });

    await live.asPerson("PATCH", `/api/v1/comments/${comment.id}`, { body: "The note, edited." });
    expect(await postOf(comment.id)).toMatchObject({ body: "The note, edited." });
    await live.asPerson("DELETE", `/api/v1/comments/${comment.id}`);

    expect((await postOf(comment.id))?.deleted_at).not.toBeNull();
    const history = await live.asPerson<{ deleted_at: string | null; entries: unknown[] | null }>(
      "GET",
      `/api/v1/comments/${comment.id}/history`
    );
    expect(history.deleted_at).not.toBeNull();
    expect(history.entries?.length).toBeGreaterThanOrEqual(1);
    expectNoMessageRoute(mark, "the issue comment's edit and delete");
  });

  // c-one-frame-family, the base's frame: a stack of its own whose first process is the base
  // release, which takes the outbox's publisher hold, and the head beside it on its database.

  test("c-one-frame-family: S3 (Claude Code) answers a direct message a base process sent as a message frame at the head's message reply route", async () => {
    const listener = running(envoy, "the Envoy stack");
    const head = await dispatchServer();
    const base = await startDispatchStack({
      work: baseDirectory,
      binary: baseBinary(),
      ...(DISPATCH_RELEASE_ONE_WEB_DIST === undefined || DISPATCH_RELEASE_ONE_WEB_DIST === ""
        ? {}
        : { webDist: DISPATCH_RELEASE_ONE_WEB_DIST }),
      env: {
        ENVOY_URL: listener.envoyUrl,
        ENVOY_ACCOUNT_TOKEN_FILE: running(identity, "the listener identity").tokenFile,
        DISPATCH_SIGNING_KEY: fixtureSecret("sig"),
      },
    });
    try {
      await until("the base to take the outbox's publisher hold", () =>
        readFileSync(base.log, "utf8").includes("dispatch outbox: took the publisher hold")
      );
      const headProcess = await base.startProcess({ binary: head });
      const headProxy = startRecordingProxy(() => headProcess.url);
      try {
        const s3 = await startClaudeSession(
          running(LEGION_TEST_CLAUDE, "LEGION_TEST_CLAUDE"),
          plugin,
          "S3",
          randomUUID(),
          { ...running(sessionStack, "the session stack"), dispatchUrl: headProxy.url },
          cleanup
        );
        const sent = await fetch(`${base.url}/api/v1/agents/${s3.sid}/messages`, {
          method: "POST",
          headers: { "Content-Type": "application/json", "X-Dispatch-User": PERSON },
          body: JSON.stringify({
            body: `Which region is primary ${randomUUID()}`,
            delivery: "btw",
          }),
        });
        const text = await sent.text();
        expect(sent.status, text).toBe(201);
        const message = z.object({ id: z.string() }).parse(JSON.parse(text)).id;

        restartRowGuard(BASE_ANSWER_LIMIT_MS);
        const answer = await until(
          `S3's answer to ${message} at the head's message reply route (no answer came within ${BASE_ANSWER_LIMIT_MS} ms)`,
          () =>
            headProxy.requests.find(
              (request) =>
                request.method === "POST" &&
                (request.path === `/api/v1/messages/${message}/reply` ||
                  request.path === `/api/v2/messages/${message}/replies`) &&
                request.status < 300
            )
        );
        console.log(`S3 answered at ${answer.status} ${answer.method} ${answer.path}`);
        const reply = await until("the answer stored as the attempt's reply", async () => {
          const rows = await base.readDatabase(
            (db) => db<{ reply_id: string | null }[]>`
              select reply_id::text from comment_deliveries
              where comment_id = ${message} and target = ${`session:${s3.sid}`} and attempt = 1`
          );
          return rows[0]?.reply_id ?? undefined;
        });
        const author = await base.readDatabase(
          (db) => db<{ author: { kind: string; id: string } }[]>`
            select author from comments where id = ${reply}`
        );
        expect(author[0]?.author).toMatchObject({ kind: "session", id: s3.sid });
      } finally {
        await headProxy.stop();
      }
    } finally {
      await base.stop();
    }
  });

  // c-rollout step 18: a session of release 1 reading its answers from a base process.

  test(
    STEP_18_ROW,
    async () => {
      useRowGuard(BASE_FIRST_LIMIT_MS);
      const ompBinary = running(LEGION_TEST_OMP, "LEGION_TEST_OMP");
      const listener = running(envoy, "the Envoy stack");
      const head = await dispatchServer();
      const local: Cleanup = [];
      // A send the base makes whose body holds a key here waits at the proxy until it is let go;
      // `reached` names each key a send has waited on.
      const held = new Map<string, Gate<"forward" | "drop">>();
      const reached = new Set<string>();
      try {
        const baseListener = startRecordingProxy(() => listener.envoyUrl, {
          before: ({ path: route, body }) => {
            if (route !== "/v1/messages/send") return undefined;
            const found = [...held].find(([marker]) => body.includes(marker));
            if (found === undefined) return undefined;
            reached.add(found[0]);
            return found[1].promise;
          },
        });
        local.push(() => baseListener.stop());
        const base = await startBaseFirst(rolloutDirectory, baseBinary(), baseListener.url);
        local.push(() => base.stop());
        const release1Process = await base.startProcess({
          binary: head,
          env: { ENVOY_URL: listener.envoyUrl },
        });
        const atBase = personAt(base.url);
        const release1 = personAt(release1Process.url);
        const rolloutIssue = await issueAt(release1, "ROLL", "Roll release 1 out beside the base");
        // S5 reads its answers from the base and sends every other request to release 1.
        const s5Proxy = startRecordingProxy(({ method, path: route }) =>
          method === "GET" && ANSWERS_ROUTE.test(route) ? base.url : release1Process.url
        );
        local.push(() => s5Proxy.stop());
        const s5 = await startOmpSession(
          ompBinary,
          "S5",
          {
            ...running(sessionStack, "the session stack"),
            dispatchUrl: s5Proxy.url,
            token: base.token,
          },
          local
        );

        interface RolloutPost {
          readonly name: string;
          readonly id: string;
          readonly body: string;
        }
        /** The three posts a base lists unmarked during the rollout, each delivered to S5. */
        const rolloutPosts = async (round: string): Promise<RolloutPost[]> => {
          const twinBody = `A base note on the rollout ${round} ${randomUUID()}`;
          const twin = CreatedPost.parse(
            await atBase("POST", `/api/v1/issues/${rolloutIssue}/messages`, {
              body: twinBody,
              target: `session:${s5.sid}`,
              delivery: "steer",
            })
          );
          const mentionBody = `A release-1 note on the rollout ${round} ${randomUUID()}`;
          const mention = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
              body: mentionBody,
              mentions: [{ target: `session:${s5.sid}` }],
              delivery: "steer",
            })
          );
          const severalBody = `A note for two sessions on the rollout ${round} ${randomUUID()}`;
          const several = CreatedPost.parse(
            await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
              body: severalBody,
              mentions: [{ target: `session:${s5.sid}` }, { target: `session:${randomUUID()}` }],
              delivery: "steer",
            })
          );
          const posts = [
            { name: "the moved issue post's comment twin", id: twin.id, body: twinBody },
            {
              name: "the release-1 issue post that mentions S5",
              id: mention.id,
              body: mentionBody,
            },
            { name: "the mirrored post with several mentions", id: several.id, body: severalBody },
          ];
          for (const post of posts) await deliveredTo(s5.sid, post.id);
          return posts;
        };

        await s5.settled();
        const takeMark = stand().turns.length;
        // The turn's first request takes a step once the posts reached S5, so S5 asks the model
        // again while their deliveries wait for the turn to end.
        const taken = await withHeldTurn(s5, [shellStep("omp", "true")], () =>
          rolloutPosts("taken")
        );
        for (const post of taken) await takingTurn("S5", takeMark, post.body);
        const turns = turnsOf("S5", takeMark);
        for (const post of taken) {
          const takes = turns.findIndex((turn) => newestText(turn).includes(post.body));
          expectNotListed(
            turns.slice(0, takes + 1),
            post.body,
            `${post.name}, while its delivery is untaken and beside the turn that takes it`
          );
        }
        const issuePost = taken[1]?.body ?? "";
        expect(
          turns.findIndex((turn) => newestText(turn).includes(issuePost)),
          "S5's requests before the release-1 issue post's card, the first of which S5 sent before the posts"
        ).toBeGreaterThan(1);

        await s5.settled();
        const stopMark = stand().turns.length;
        const withdrawn = await withHeldTurn(s5, STOPPED, async (turnId) => {
          const posts = await rolloutPosts("withdrawn");
          const stopped = StopAnswer.parse(
            await release1("POST", `/api/v2/agents/${encodeURIComponent(s5.sid)}/interrupts`, {
              turn_id: turnId,
            })
          );
          expect(stopped.outcome, "the Stop of S5's turn").toBe("stopped");
          return posts;
        });
        await promptedTurn(s5, "What is left of the rollout?");
        const later = turnsOf("S5", stopMark);
        for (const post of withdrawn) {
          expectNotListed(later, post.body, `${post.name}, once a stop withdrew it`);
        }

        const unreceived = randomUUID();
        const gate = Promise.withResolvers<"forward" | "drop">();
        held.set(unreceived, gate);
        const fourthBody = `A fourth note on the rollout ${unreceived}`;
        const fourth = CreatedPost.parse(
          await release1("POST", `/api/v1/issues/${rolloutIssue}/comments`, {
            body: fourthBody,
            mentions: [{ target: `session:${s5.sid}` }],
            delivery: "steer",
          })
        );
        await until("the base's send of the fourth post, held before the listener", () =>
          reached.has(unreceived) ? true : undefined
        );
        const shown = await promptedTurn(s5, "Read what people wrote.");
        const list = currentAnswers(shown);
        expect(
          timesIn(list, fourthBody),
          `the post whose delivery S5 has not received, shown as a mention:\n${list}`
        ).toBeGreaterThan(0);
        expect(
          framesOf(running(frames, "the frame capture"), s5.sid, fourth.id),
          "the frames of the fourth post on S5's subject"
        ).toEqual([]);
        gate.resolve("forward");

        const listed = await answersOf(
          atBase,
          s5.sid,
          "command_outcomes=true&targeted_comments=true"
        );
        for (const post of [
          ...taken,
          { name: "the fourth post", id: fourth.id, body: fourthBody },
        ]) {
          expect(
            listed
              .filter((item) => item.id === post.id && item.kind === "comment")
              .map((item) => item.targeted === true),
            `the base's listing of ${post.name}, which carries no targeted mark`
          ).toEqual([false]);
        }
        expect(
          s5Proxy.requests.filter(
            (request) =>
              request.method === "GET" && ANSWERS_ROUTE.test(request.path) && request.status === 200
          ).length,
          "S5's answers reads the base answered"
        ).toBeGreaterThan(0);
      } finally {
        for (const gate of held.values()) gate.resolve("drop");
        for (const step of local.splice(0).reverse()) await step();
      }
    },
    BASE_FIRST_LIMIT_MS
  );
});
