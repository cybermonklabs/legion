import { expect, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
import { agentInputSubject } from "@legion/contracts/envoy-native";
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";
import { until } from "@legion/test-fixtures/wait";
import type { ConnectionOptions } from "@nats-io/nats-core";
import { type FakeDispatchCall, fakeDispatchFetch } from "../../test/fake-dispatch";
import { envelopeText } from "../../test/native/envelope-text";
import { rightsTo, SESSION } from "../../test/native/hub-bench";
import { Bench } from "../../test/native/mail-bench";
import { bearerCredential } from "../bearer";
import { type ListenOptions, listen } from "../dispatch-listen";
import { ListenInbox } from "../listen-inbox";
import { lastListener } from "../listen-record";

const POST = "77777777-7777-4777-8777-777777777777";
const AGENT_TOKEN = fixtureSecret("dsp");
const HUB_TOKEN = fixtureSecret("hub");
const TOKENS = `/api/v2/agents/${SESSION}/envoy-tokens`;
const TAKEN = `/api/v2/comments/${POST}/deliveries/1/state`;
const RECEIVES = `Session ${SESSION} receives its messages from Envoy now.`;

const hubToken = (projects: readonly string[] = ["ACME"]) =>
  Response.json(
    {
      access_token: HUB_TOKEN,
      token_type: "DPoP",
      expires_in: 900,
      envoy_path: "native",
      authority: rightsTo(...projects),
    },
    { status: 201 }
  );

/** Dispatch's answer to a write names the write's key, or the client takes it for a proxy's page. */
const answering =
  (body: unknown, status = 200) =>
  ({ headers }: FakeDispatchCall) => {
    const key = headers.get(IDEMPOTENCY_KEY_HEADER) ?? "";
    return Response.json(body, { status, headers: { [IDEMPOTENCY_KEY_HEADER]: key } });
  };

const TAKEN_POST = {
  comment_id: POST,
  attempt: 1,
  body: "The whole text.",
  delivery: "aside",
  accepted_as: "aside",
};

const root = temporaryDirectory("dispatch-listen-");

type Answers = Readonly<Record<string, (call: FakeDispatchCall) => Response | Promise<Response>>>;

class Rig {
  readonly bench = new Bench();
  readonly directory = mkdtempSync(join(root, "session-"));
  readonly presented: string[] = [];
  readonly inbox = new ListenInbox(this.directory);
  said: string[] = [];
  calls: readonly FakeDispatchCall[] = [];
  code: number | undefined;
  /** What is unread at the moment of the command's end, when its process would exit. */
  unreadAtEnd: readonly string[] = [];
  #done = Promise.resolve();

  start(options: Partial<ListenOptions> = {}, answers: Answers = {}): void {
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: (call) =>
        (answers[call.url.pathname] ?? { [TOKENS]: () => hubToken() }[call.url.pathname])?.(call) ??
        Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    });
    this.calls = calls;
    for (const name of this.inbox.unread()) this.inbox.remove(name);
    this.said = [];
    this.code = undefined;
    this.#done = listen({
      server: "nats://unused",
      follow: [],
      session: SESSION,
      directory: this.directory,
      config: { url: "https://dispatch.example.com", credential: bearerCredential(AGENT_TOKEN) },
      cwd: "/work",
      version: "1.2.3",
      fetchImpl,
      say: (text) => this.said.push(text),
      clock: this.bench.clock,
      dial: async (dialing: ConnectionOptions) => {
        if (typeof dialing.authenticator !== "function") throw new Error("no authenticator");
        const auth = await dialing.authenticator("nonce");
        if (auth === undefined || !("auth_token" in auth)) throw new Error("no token");
        this.presented.push(auth.auth_token);
        return this.bench.dial();
      },
      ...options,
    }).then((code) => {
      this.unreadAtEnd = this.unread;
      this.code = code;
    });
  }

  /** What the command keeps for the agent of its newest start. */
  get unread(): readonly string[] {
    return this.inbox.unread().map((name) => this.inbox.read(name));
  }

  until(what: string, isDone: () => boolean): Promise<true> {
    return until(what, async () => {
      await this.bench.run(50);
      return isDone();
    });
  }

  ready(): Promise<true> {
    return this.until("the command to receive", () => this.said.includes(RECEIVES));
  }

  keeps(text: string): Promise<true> {
    return this.until(`the command to keep ${text}`, () => this.unread.join("").includes(text));
  }

  async stop(signal: NodeJS.Signals = "SIGTERM"): Promise<number | undefined> {
    process.emit(signal);
    return await this.ended();
  }

  async ended(): Promise<number | undefined> {
    await this.until("the command's end", () => this.code !== undefined);
    await this.#done;
    return this.code;
  }

  postAside(): void {
    const target = `session:${SESSION}`;
    const author = { kind: "user", id: "alice" };
    const event = {
      id: 61,
      issue_key: null,
      artifact_id: null,
      project: "",
      seq: 2,
      type: "comment.created",
      actor: author,
      notify: true,
      created_at: "2026-12-21T00:00:01Z",
      payload: {
        id: POST,
        issue_key: null,
        artifact_id: null,
        artifact_name: "",
        direct_session_id: SESSION,
        broadcast_id: null,
        author,
        body: "The text on the wire.",
        reply_to: null,
        answers: null,
        ask_id: null,
        created_at: "2026-12-21T00:00:00Z",
        edited_at: null,
        deleted_at: null,
        deleted_by: null,
        mentions: [{ target, delivery: "aside", session_id: SESSION }],
        deliveries: [],
        reply_block: null,
      },
    };
    this.bench.service.store(SESSION, {
      id: "a".repeat(64),
      body: JSON.stringify({
        ...JSON.parse(envelopeText("a post", "dispatch")),
        topic: `notifications.agent.${SESSION}`,
        payload: JSON.stringify({
          event,
          delivery: { attempt: 1, mode: "aside", comment_id: POST, target },
        }),
      }),
      origin_subject: `notifications.agent.${SESSION}`,
    });
  }
}

test("a message is kept once, and a new start of the session keeps only what is new", async () => {
  const r = new Rig();
  r.start();
  await r.ready();
  r.bench.store(1);
  await r.keeps("m1");
  expect(await r.stop()).toBe(143);
  expect(r.unread).toHaveLength(1);
  expect(r.presented).toEqual([HUB_TOKEN]);
  const key = join(r.directory, "listen-key.pem");
  const pem = readFileSync(key, "utf8");

  r.bench.store(2);
  r.start();
  await r.keeps("m2");
  expect(await r.stop("SIGINT")).toBe(130);
  expect(r.unread.join("")).not.toContain("m1");
  expect(readFileSync(key, "utf8")).toBe(pem);

  const files = readdirSync(r.directory, { recursive: true, withFileTypes: true });
  expect(files.map(({ name }) => name)).toContain("unread");
  for (const file of files) {
    const path = join(file.parentPath, file.name);
    expect([path, statSync(path).mode & 0o077]).toEqual([path, 0]);
    for (const secret of [AGENT_TOKEN, HUB_TOKEN])
      if (file.isFile()) expect(readFileSync(path, "utf8")).not.toContain(secret);
  }
  for (const secret of [AGENT_TOKEN, HUB_TOKEN]) expect(r.said.join("")).not.toContain(secret);
});

test("a signal while Dispatch confirms a message loses nothing, and the next start brings it no second time", async () => {
  const r = new Rig();
  const taken = answering(TAKEN_POST);
  const takenAmidTheEnd = async (call: FakeDispatchCall) => {
    process.emit("SIGTERM");
    r.bench.break();
    await r.bench.run(20_000);
    return taken(call);
  };
  r.start({}, { [TAKEN]: takenAmidTheEnd });
  await r.ready();
  r.postAside();
  expect(await r.ended()).toBe(143);
  expect(r.unreadAtEnd).toEqual([expect.stringContaining("The whole text.")]);
  const reported = () => r.bench.service.place(SESSION).seq;
  expect(reported()).toBe(0n);

  r.bench.store(2);
  r.start({}, { [TAKEN]: taken });
  await r.keeps("m2");
  await r.until("the receipt of both", () => reported() === 2n);
  await r.stop();
  expect(r.unread).toHaveLength(1);
  expect(r.calls.filter(({ url }) => url.pathname === TAKEN)).toEqual([]);
});

test("the session follows the topics of its newest start and no others", async () => {
  const r = new Rig();
  const topics = () => r.bench.service.list(SESSION)?.topics;
  const [one, two] = [
    "notifications.dispatch.ACME-1.>",
    "notifications.dispatch.ACME-2.>",
  ] as const;
  r.start({ follow: [one] });
  await r.until("the first topic", () => topics()?.length === 1);
  await r.ready();
  await r.stop();
  expect(topics()).toEqual([one]);
  r.start({ follow: [two] });
  await r.until("the second topic", () => topics()?.[0] === two);
  expect(topics()).toEqual([two]);
  await r.ready();
  await r.stop();
  expect(topics()).toEqual([two]);
});

test("a person's message is confirmed with Dispatch, whose text is the one printed", async () => {
  const r = new Rig();
  r.start({}, { [TAKEN]: answering(TAKEN_POST) });
  await r.ready();
  r.postAside();
  await r.keeps("The whole text.");
  expect(r.unread.join("")).not.toContain("The text on the wire.");
  const call = r.calls.find(({ url }) => url.pathname === TAKEN);
  expect(call?.method).toBe("PUT");
  expect(JSON.parse(call?.body ?? "")).toMatchObject({
    state: "accepted",
    actor: { kind: "session", id: SESSION },
  });
  await r.stop();
});

test("a person's message that Dispatch does not confirm comes with a warning", async () => {
  const r = new Rig();
  const refusal = { code: "STALE_ATTEMPT", error: "a later attempt" };
  r.start({}, { [TAKEN]: answering(refusal, 409) });
  await r.ready();
  r.postAside();
  await r.keeps("The text on the wire.");
  expect(r.unread.join("")).toStartWith("Dispatch did not confirm this message");
  expect(r.unread.join("")).toContain("It was written at 1970-01-01T00:00:00Z.");
  expect(r.unread.join("")).toContain("ask its writer before you act on it");
  expect(r.said.at(-1)).toContain("a later attempt");
  await r.stop();
});

test.each([
  ["withdrawn", 200, { ...TAKEN_POST, withdrawn_at: "2026-12-21T00:00:02Z" }],
  ["withdrawn before it was taken", 409, { code: "ACCEPT_WITHDRAWN", error: "withdrawn" }],
])("a person's message that is %s is not shown", async (_, status, answer) => {
  const r = new Rig();
  r.start({}, { [TAKEN]: answering(answer, status) });
  await r.ready();
  r.postAside();
  r.bench.store(1);
  await r.keeps("m1");
  expect(r.unread).toHaveLength(1);
  await r.stop();
});

test("messages that were lost are told to the reader", async () => {
  const r = new Rig();
  r.start();
  await r.ready();
  r.bench.service.noteGap(SESSION, { since: r.bench.clock.now() - 100 });
  await r.bench.run(90_000);
  await r.keeps("Messages to this session");
  expect(r.unread.join("")).toContain("may be missing");
  await r.stop();
});

test("a lost record of the session is told, and its messages can come again", async () => {
  const r = new Rig();
  writeFileSync(join(r.directory, "listen.json"), "{");
  r.start();
  await r.keeps("was lost");
  await r.ready();
  await r.stop();
});

const revoked = { code: "TOKEN_REVOKED", error: "revoked" };

test("a refusal for good ends the command with its reason, which the next reader gets too", async () => {
  const r = new Rig();
  const server = "wss://envoy.example.com/v1/";
  const follow = ["notifications.dispatch.ACME-1.>"];
  r.start({ follow, server }, { [TOKENS]: () => Response.json(revoked, { status: 401 }) });
  expect(await r.ended()).toBe(1);
  expect(r.said.join("\n")).toContain("This agent token was revoked.");
  expect(r.unread).toEqual([]);
  expect(lastListener(r.directory)).toEqual({
    command: `dispatch listen --server ${server} --follow 'notifications.dispatch.ACME-1.>'`,
    reason: expect.stringContaining("This agent token was revoked."),
  });
  r.start({ follow });
  await r.ready();
  await r.stop();
  expect(lastListener(r.directory).reason).toBeUndefined();
});

test.each([
  ["with", answering(revoked, 401)],
  ["without", () => Response.json(revoked, { status: 401 })],
])(
  "a revoked token, told %s the key of the write, ends the command at the first message, which stays at Envoy",
  async (_, answer) => {
    const r = new Rig();
    r.start({}, { [TAKEN]: answer });
    await r.ready();
    r.postAside();
    expect(await r.ended()).toBe(1);
    expect(r.said.at(-1)).toContain("This agent token was revoked.");
    expect(r.unread).toEqual([]);
    r.start({}, { [TAKEN]: answering(TAKEN_POST) });
    await r.keeps("The whole text.");
    await r.stop();
  }
);

test("a message of another session is left alone, and one of Legion's daemon says so", async () => {
  const r = new Rig();
  const other = "notifications.agent.ses_other";
  r.start({ follow: [other] });
  await r.ready();
  const store = (id: string, origin_subject: string) =>
    r.bench.service.store(SESSION, {
      id: id.repeat(64),
      body: envelopeText(`from ${id}`),
      origin_subject,
      project: "ACME",
    });
  store("a", other);
  await r.until("the word on the message", () =>
    r.said.join("").includes("is for another session")
  );
  store("b", agentInputSubject("acme", SESSION, "instruction"));
  await r.keeps("from b");
  expect(r.unread.join("")).not.toContain("from a");
  expect(r.unread.at(-1)).toStartWith("Legion's daemon for ACME sent this");
  await r.stop();
});

test("a message that waits here while its project is taken away is not kept", async () => {
  const r = new Rig();
  const isReleased = Promise.withResolvers<void>();
  let projects = ["ACME", "OPS"];
  r.bench.rights(projects);
  r.start(
    {},
    {
      [TOKENS]: () => hubToken(projects),
      [TAKEN]: async (call) => {
        await isReleased.promise;
        return answering(TAKEN_POST)(call);
      },
    }
  );
  await r.ready();
  r.postAside();
  r.bench.store(1, "ACME");
  r.bench.store(2, "OPS");
  const isAsked = () => r.calls.some(({ url }) => url.pathname === TAKEN);
  await r.until("the request for the first message", isAsked);
  projects = ["OPS"];
  r.bench.rights(projects);
  r.bench.service.store(SESSION, {
    id: "f".repeat(64),
    body: "",
    project: "ACME",
    kind: "project_removed",
  });
  await r.bench.run(1_000);
  isReleased.resolve();
  await r.keeps("m2");
  await r.stop();
  expect(r.unread.join("")).not.toContain("m1");
});

test.each([
  ["others can read", (key: string) => chmodSync(key, 0o640)],
  ["is a directory", (key: string) => mkdirSync(key)],
])("a key of the session that %s is not used", async (_, spoil) => {
  const r = new Rig();
  const key = join(r.directory, "listen-key.pem");
  if (_ === "others can read") writeFileSync(key, "a key", { mode: 0o600 });
  spoil(key);
  r.start();
  expect(await r.ended()).toBe(2);
  expect(r.said).toEqual([expect.stringContaining(`The session's key ${key} is not a file`)]);
  expect(r.calls).toEqual([]);
});
