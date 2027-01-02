import { expect, test } from "bun:test";
import { existsSync, mkdtempSync, readFileSync, statSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { IDEMPOTENCY_KEY_HEADER } from "@legion/contracts";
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

const POST = "77777777-7777-4777-8777-777777777777";
const AGENT_TOKEN = fixtureSecret("dsp");
const HUB_TOKEN = fixtureSecret("hub");
const TOKENS = `/api/v2/agents/${SESSION}/envoy-tokens`;
const TAKEN = `/api/v2/comments/${POST}/deliveries/1/state`;
const RECEIVES = `Session ${SESSION} receives its messages from Envoy now.`;

const hubToken = () =>
  Response.json(
    {
      access_token: HUB_TOKEN,
      token_type: "DPoP",
      expires_in: 900,
      envoy_path: "native",
      authority: rightsTo("ACME"),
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

type Answers = Readonly<Record<string, (call: FakeDispatchCall) => Response>>;

class Rig {
  readonly bench = new Bench();
  readonly directory = mkdtempSync(join(root, "session-"));
  readonly presented: string[] = [];
  printed: string[] = [];
  said: string[] = [];
  calls: readonly FakeDispatchCall[] = [];
  code: number | undefined;
  #done = Promise.resolve();

  start(options: Partial<ListenOptions> = {}, answers: Answers = {}): void {
    const { calls, fetchImpl } = fakeDispatchFetch({
      handler: (call) =>
        (answers[call.url.pathname] ?? { [TOKENS]: hubToken }[call.url.pathname])?.(call) ??
        Response.json({ code: "NOT_FOUND", error: call.url.pathname }, { status: 404 }),
    });
    this.calls = calls;
    this.printed = [];
    this.said = [];
    this.code = undefined;
    this.#done = listen({
      server: "nats://unused",
      follow: [],
      untilMessage: false,
      session: SESSION,
      directory: this.directory,
      config: { url: "https://dispatch.example.com", credential: bearerCredential(AGENT_TOKEN) },
      cwd: "/work",
      version: "1.2.3",
      fetchImpl,
      print: (text) => this.printed.push(text),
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
      this.code = code;
    });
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

  shows(text: string): Promise<true> {
    return this.until(`the command to print ${text}`, () => this.printed.join("").includes(text));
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

test("a message is printed once, and a new start of the session prints only what is new", async () => {
  const r = new Rig();
  r.start();
  await r.ready();
  r.bench.store(1);
  await r.shows("m1");
  expect(await r.stop()).toBe(143);
  expect(r.printed).toHaveLength(1);
  expect(r.presented).toEqual([HUB_TOKEN]);
  const key = join(r.directory, "listen-key.pem");
  const pem = readFileSync(key, "utf8");
  expect(statSync(key).mode & 0o777).toBe(0o600);

  r.bench.store(2);
  r.start();
  await r.shows("m2");
  expect(await r.stop("SIGINT")).toBe(130);
  expect(r.printed.join("")).not.toContain("m1");
  expect(readFileSync(key, "utf8")).toBe(pem);
  expect(existsSync(join(r.directory, "listen.pid"))).toBe(false);
  for (const secret of [AGENT_TOKEN, HUB_TOKEN])
    for (const text of [
      ...r.printed,
      ...r.said,
      readFileSync(join(r.directory, "listen.json"), "utf8"),
    ])
      expect(text).not.toContain(secret);
});

test("a message whose receipt never arrives is not printed again by the next start", async () => {
  const r = new Rig();
  const shown: string[] = [];
  r.start({
    print: (text) => {
      shown.push(text);
      r.bench.break();
      process.emit("SIGTERM");
    },
  });
  await r.ready();
  r.bench.store(1);
  expect(await r.ended()).toBe(143);
  expect(shown).toHaveLength(1);
  const reported = () => r.bench.service.place(SESSION).seq;
  expect(reported()).toBe(0n);

  r.bench.store(2);
  r.start();
  await r.shows("m2");
  await r.until("the receipt of both", () => reported() === 2n);
  await r.stop();
  expect(r.printed).toHaveLength(1);
});

test("--until-message ends with success once what waits is printed", async () => {
  const r = new Rig();
  r.start();
  await r.ready();
  await r.stop();
  r.bench.store(1);
  r.bench.store(2);
  r.start({ untilMessage: true });
  expect(await r.ended()).toBe(0);
  expect(r.printed.map((text) => /m\d/.exec(text)?.[0])).toEqual(["m1", "m2"]);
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
  await r.shows("The whole text.");
  expect(r.printed.join("")).not.toContain("The text on the wire.");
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
  await r.shows("The text on the wire.");
  expect(r.printed.join("")).toStartWith("Dispatch did not confirm this message");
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
  await r.shows("m1");
  expect(r.printed).toHaveLength(1);
  await r.stop();
});

test("messages that were lost are told to the reader", async () => {
  const r = new Rig();
  r.start();
  await r.ready();
  r.bench.service.noteGap(SESSION, { since: r.bench.clock.now() - 100 });
  await r.bench.run(90_000);
  await r.shows("Messages to this session");
  expect(r.printed.join("")).toContain("may be missing");
  await r.stop();
});

test("a lost record of the session is told, and its messages can come again", async () => {
  const r = new Rig();
  writeFileSync(join(r.directory, "listen.json"), "{");
  r.start();
  await r.shows("was lost");
  await r.ready();
  await r.stop();
});

test("a refusal for good ends the command with its reason", async () => {
  const r = new Rig();
  const revoked = () => Response.json({ code: "TOKEN_REVOKED", error: "revoked" }, { status: 401 });
  r.start({}, { [TOKENS]: revoked });
  expect(await r.ended()).toBe(1);
  expect(r.said.join("\n")).toContain("This agent token was revoked.");
  expect(r.printed).toEqual([]);
});

test("a second listener of the same session is refused and leaves the first alone", async () => {
  const r = new Rig();
  const other = Bun.spawn(["sleep", "30"]);
  try {
    writeFileSync(join(r.directory, "listen.pid"), String(other.pid));
    r.start();
    expect(await r.ended()).toBe(2);
    expect(r.said).toEqual([expect.stringContaining(`in process ${other.pid}`)]);
    expect(r.calls).toEqual([]);
  } finally {
    other.kill();
    await other.exited;
  }
  r.start();
  await r.ready();
  await r.stop();
});
