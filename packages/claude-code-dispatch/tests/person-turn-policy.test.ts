import { afterEach, describe, expect, test } from "bun:test";
import { mkdtemp, readFile, rm } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import type { DispatchDelivery } from "@legion/envoy-client/delivery";
import { type DispatchClient, DispatchServiceError } from "@legion/envoy-client/dispatch-http";
import type { HostAbiDisposition, HostAbiServer } from "@legion/host-abi";
import { HostAbiClient, startHostAbiServer } from "@legion/host-abi";
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn";
import {
  bypassesSubscriber,
  type PersonTurnAccepted,
  parseDisposition,
} from "@legion/pi-shared/person-turn-event";
import {
  readUserTurnState,
  type UserTurnState,
  type UserTurnStateFile,
  userTurnState,
} from "../../claude-envoy/src/user-turn-state";
import {
  createSubscriberHandler,
  fileBackedRetained,
  type SubscriberState,
} from "../src/dispatch-subscriber";

const cleanups: (() => Promise<void>)[] = [];
afterEach(async () => {
  for (const fn of cleanups.splice(0)) {
    await fn().catch(() => {});
  }
});

async function createStateDir(): Promise<string> {
  const dir = await mkdtemp(join(tmpdir(), "dispatch-test-"));
  cleanups.push(async () => rm(dir, { recursive: true, force: true }));
  return dir;
}

interface FakeDispatchResponse {
  message_id: string;
  body: string;
  delivery: "aside" | "steer";
  session_id: string;
  id: string;
  attempt: number;
  accepted_at: string;
  accepted_as: "user_turn";
}

class FakeDispatchClient {
  readonly calls: Array<{ method: string; args: unknown[] }> = [];
  private nextResponse: FakeDispatchResponse | Error | undefined;
  onAccept: (() => void) | undefined;

  respondWith(response: FakeDispatchResponse): void {
    this.nextResponse = response;
  }

  failWith(error: Error): void {
    this.nextResponse = error;
  }

  async acceptMessageDelivery(
    messageId: string,
    attempt: number,
    take: unknown,
    checkRecipient: () => void,
    _timing?: unknown,
    _requestKey?: string
  ): Promise<FakeDispatchResponse> {
    this.calls.push({ method: "acceptMessageDelivery", args: [messageId, attempt, take] });
    checkRecipient();
    if (this.onAccept !== undefined) {
      this.onAccept();
      this.onAccept = undefined;
    }
    const response = this.nextResponse;
    if (response instanceof Error) {
      this.nextResponse = undefined;
      throw response;
    }
    if (response === undefined) {
      throw new Error("FakeDispatchClient: no response configured");
    }
    this.nextResponse = undefined;
    return response;
  }

  async acceptCommentDelivery(...args: unknown[]): Promise<FakeDispatchResponse> {
    this.calls.push({ method: "acceptCommentDelivery", args });
    throw new Error("FakeDispatchClient: comments not supported in test");
  }

  async deliveryReply(...args: unknown[]): Promise<void> {
    this.calls.push({ method: "deliveryReply", args });
  }
}

function withdrawnError(): DispatchServiceError {
  return new DispatchServiceError("ACCEPT_WITHDRAWN", 409, "ACCEPT_WITHDRAWN");
}

function fakeResponse(
  messageId: string,
  body: string,
  delivery: "aside" | "steer" = "aside",
  attempt = 1
): FakeDispatchResponse {
  return {
    message_id: messageId,
    body,
    delivery,
    session_id: "test-session",
    id: messageId,
    attempt,
    accepted_at: "2026-12-28T00:00:01Z",
    accepted_as: "user_turn",
  };
}

interface SubscriberHarness {
  readonly server: HostAbiServer;
  readonly client: HostAbiClient;
  readonly fakeDispatch: FakeDispatchClient;
  readonly durableState: UserTurnState;
  readonly stateDir: string;
  readonly stateFile: string;
  readonly state: SubscriberState;
  deliver(messageId: string, overrides?: Record<string, unknown>): Promise<HostAbiDisposition>;
}

function makeDelivery(overrides: Partial<DispatchDelivery> = {}): DispatchDelivery {
  return {
    resource: "message",
    id: "msg-001",
    attempt: 1,
    mode: "aside",
    replyFields: {},
    issueKey: null,
    body: "Hello from Dispatch",
    ...overrides,
  } as DispatchDelivery;
}

function makeEventData(
  overrides: Record<string, unknown> = {},
  deliveryOverrides: Partial<DispatchDelivery> = {}
): Record<string, unknown> {
  const delivery = makeDelivery(deliveryOverrides);
  return {
    type: "person-turn",
    content: delivery.body,
    session: "test-session",
    generation: 1,
    conversation: "conv-001",
    delivery,
    envelopeSource: "dispatch",
    actor: { kind: "user", id: "user-001" },
    storedAt: "2026-12-28T00:00:00Z",
    ...overrides,
  };
}

interface HarnessOptions {
  disableRetained?: boolean;
  stateDir?: string;
  stateFile?: string;
}

async function createHarness(opts: HarnessOptions = {}): Promise<SubscriberHarness> {
  const stateDir = opts.stateDir ?? (await createStateDir());
  const stateFile = opts.stateFile ?? join(stateDir, "turns.json");

  const restored = await readUserTurnState(stateFile).catch(
    (): UserTurnStateFile => ({ handled: [], commands: [], rows: [] })
  );
  const durableState = userTurnState(stateFile, restored);

  const server = await startHostAbiServer({ hostPid: process.pid });
  cleanups.push(() => server.stop());

  server.onMethod("turn-state", async (_session, params) => {
    const p = params as { action?: string; key?: string } | undefined;
    if (typeof p?.key !== "string") return { error: "missing key" };
    if (p.action === "handled") return { handled: durableState.handled(p.key) };
    if (p.action === "handle") {
      await durableState.handle(p.key);
      return { ok: true };
    }
    return { error: `unknown action: ${p.action}` };
  });

  server.onMethod("conversation", async () => ({
    state: "open",
    conversation: "conv-001",
  }));

  const gen = server.register({
    session: "test-session",
    major: 1,
    capabilities: ["turn", "stop", "conversation"],
  });

  const client = new HostAbiClient({ socketPath: server.socketPath });

  const fakeDispatch = new FakeDispatchClient();

  const retained = opts.disableRetained ? undefined : fileBackedRetained(stateDir);

  const subscriberState: SubscriberState = {
    generation: gen,
    conversation: "conv-001",
    acceptedCount: 0,
    lastAccepted: undefined,
    lastRefused: undefined,
  };

  const handlePersonTurn = createSubscriberHandler({
    session: "test-session",
    hostAbi: client,
    dispatch: async () => fakeDispatch as unknown as DispatchClient,
    retained,
    state: subscriberState,
  });

  const conn = await client.connect("test-session");
  cleanups.push(async () => conn.close());
  conn.onEvent(handlePersonTurn);
  await conn.subscribe();

  return {
    server,
    client,
    fakeDispatch,
    durableState,
    stateDir,
    stateFile,
    state: subscriberState,
    async deliver(
      messageId: string,
      overrides: Record<string, unknown> = {}
    ): Promise<HostAbiDisposition> {
      const deliveryOverrides =
        typeof overrides.delivery === "object" && overrides.delivery !== null
          ? (overrides.delivery as Partial<DispatchDelivery>)
          : {};
      const { delivery: _, ...rest } = overrides;
      const data = makeEventData(rest, { id: messageId, ...deliveryOverrides });
      return server.deliver("test-session", messageId, data);
    },
  };
}

describe("fresh delivery: aside turn accepted and recorded durably", () => {
  test("accepted turn returns accepted disposition and persists handled key on disk", async () => {
    const h = await createHarness();
    h.fakeDispatch.respondWith(fakeResponse("msg-001", "Hello from Dispatch"));
    const disp = await h.deliver("msg-001");
    expect(disp.accepted).toBe(true);
    const result = parseDisposition(disp.result);
    expect(result).not.toBeUndefined();
    expect(result?.kind).toBe("accepted");
    const acc = result as PersonTurnAccepted;
    expect(acc.body).toBe("Hello from Dispatch");
    expect(acc.mode).toBe("aside");
    expect(acc.conversation).toBe("conv-001");

    const key = handledAttemptKey("msg-001", 1);
    expect(h.durableState.handled(key)).toBe(true);

    const diskContent = await readFile(h.stateFile, "utf8");
    const parsed = JSON.parse(diskContent) as UserTurnStateFile;
    expect(parsed.handled).toContain(key);

    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );

    expect(h.state.acceptedCount).toBe(1);
    expect(h.state.lastAccepted?.messageId).toBe("msg-001");
  });
});

describe("process restart: disk-backed state survives handler destruction", () => {
  test("destroy old handler/client, recreate from same state file, retry with retained", async () => {
    const stateDir = await createStateDir();
    const stateFile = join(stateDir, "turns.json");

    const h1 = await createHarness({ stateDir, stateFile });
    h1.fakeDispatch.respondWith(fakeResponse("msg-R01", "First run"));
    const d1 = await h1.deliver("msg-R01", {
      delivery: makeDelivery({ id: "msg-R01", body: "First run" }),
      content: "First run",
    });
    expect(d1.accepted).toBe(true);

    const key = handledAttemptKey("msg-R01", 1);
    expect(h1.durableState.handled(key)).toBe(true);
    const diskContent1 = await readFile(stateFile, "utf8");
    expect(JSON.parse(diskContent1).handled).toContain(key);

    const retainedPath = join(stateDir, "retained-acceptance", "msg-R01_1.json");
    const retainedContent = await readFile(retainedPath, "utf8");
    expect(JSON.parse(retainedContent).key).toBeTruthy();

    await h1.server.stop();

    const h2 = await createHarness({ stateDir, stateFile });

    expect(h2.durableState.handled(key)).toBe(true);

    h2.fakeDispatch.respondWith(fakeResponse("msg-R01", "First run"));
    const d2 = await h2.deliver("msg-R01", {
      delivery: makeDelivery({ id: "msg-R01", body: "First run" }),
      content: "First run",
    });
    expect(d2.accepted).toBe(true);
    expect(h2.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );
  });

  test("CONTROL: restart WITHOUT retained file — handled but no proof, turn lost", async () => {
    const stateDir = await createStateDir();
    const stateFile = join(stateDir, "turns.json");

    const restored1 = await readUserTurnState(stateFile).catch(
      (): UserTurnStateFile => ({ handled: [], commands: [], rows: [] })
    );
    const state1 = userTurnState(stateFile, restored1);
    const key = handledAttemptKey("msg-R02", 1);
    await state1.handle(key);

    const diskContent = await readFile(stateFile, "utf8");
    expect(JSON.parse(diskContent).handled).toContain(key);

    const h2 = await createHarness({ stateDir, stateFile });

    expect(h2.durableState.handled(key)).toBe(true);

    const disp = await h2.deliver("msg-R02", {
      delivery: makeDelivery({ id: "msg-R02", body: "No retained" }),
      content: "No retained",
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
    expect(h2.fakeDispatch.calls).toHaveLength(0);
  });

  test("CONTROL: restart WITHOUT persistence (disableRetained) — replay fails", async () => {
    const stateDir = await createStateDir();
    const stateFile = join(stateDir, "turns.json");

    const h1 = await createHarness({ stateDir, stateFile, disableRetained: true });
    h1.fakeDispatch.respondWith(fakeResponse("msg-R03", "First run"));
    const d1 = await h1.deliver("msg-R03", {
      delivery: makeDelivery({ id: "msg-R03", body: "First run" }),
      content: "First run",
    });
    expect(d1.accepted).toBe(true);

    const key = handledAttemptKey("msg-R03", 1);
    expect(h1.durableState.handled(key)).toBe(true);

    await h1.server.stop();

    const h2 = await createHarness({ stateDir, stateFile, disableRetained: true });
    expect(h2.durableState.handled(key)).toBe(true);

    h2.fakeDispatch.respondWith(fakeResponse("msg-R03", "First run"));
    const d2 = await h2.deliver("msg-R03", {
      delivery: makeDelivery({ id: "msg-R03", body: "First run" }),
      content: "First run",
    });
    expect(d2.accepted).toBe(false);
    const result = parseDisposition(d2.result);
    expect(result?.kind).toBe("refused");
  });
});

describe("repeat: handled key with retained request retries acceptance", () => {
  test("re-delivery after handle+crash uses retained file to retry HTTP accept", async () => {
    const h = await createHarness();

    h.fakeDispatch.respondWith(fakeResponse("msg-002", "First attempt"));
    const d1 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    });
    expect(d1.accepted).toBe(true);
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );

    const key = handledAttemptKey("msg-002", 1);
    expect(h.durableState.handled(key)).toBe(true);

    h.fakeDispatch.respondWith(fakeResponse("msg-002", "First attempt"));
    const d2 = await h.deliver("msg-002", {
      delivery: makeDelivery({ id: "msg-002", body: "First attempt" }),
      content: "First attempt",
    });
    expect(d2.accepted).toBe(true);
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      2
    );
  });
});

describe("generation guard: mutation during blocked I/O", () => {
  test("generation change BEFORE event returns refused", async () => {
    const h = await createHarness();
    h.state.generation = 2;

    const disp = await h.deliver("msg-005", {
      delivery: makeDelivery({ id: "msg-005" }),
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
    expect(h.fakeDispatch.calls).toHaveLength(0);
  });

  test("null generation (unregistered) returns refused", async () => {
    const h = await createHarness();
    h.state.generation = null;

    const disp = await h.deliver("msg-006", {
      delivery: makeDelivery({ id: "msg-006" }),
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
  });

  test("generation mutation DURING Dispatch HTTP call → post-await refused", async () => {
    const h = await createHarness();

    h.fakeDispatch.respondWith(fakeResponse("msg-GEN", "During I/O"));
    h.fakeDispatch.onAccept = () => {
      h.state.generation = 999;
    };

    const disp = await h.deliver("msg-GEN", {
      delivery: makeDelivery({ id: "msg-GEN", body: "During I/O" }),
      content: "During I/O",
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );
  });
});

describe("conversation guard: mutation during blocked I/O", () => {
  test("conversation change BEFORE event returns refused", async () => {
    const h = await createHarness();
    h.state.conversation = "conv-002";

    const disp = await h.deliver("msg-007", {
      delivery: makeDelivery({ id: "msg-007" }),
      conversation: "conv-001",
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
  });

  test("conversation mutation DURING Dispatch HTTP call → post-await refused", async () => {
    const h = await createHarness();

    h.fakeDispatch.respondWith(fakeResponse("msg-CONV", "During I/O"));
    h.fakeDispatch.onAccept = () => {
      h.state.conversation = "conv-switched";
    };

    const disp = await h.deliver("msg-CONV", {
      delivery: makeDelivery({ id: "msg-CONV", body: "During I/O" }),
      content: "During I/O",
      conversation: "conv-001",
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("refused");
    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );
  });
});

describe("withdrawal: Dispatch 409 returns withdrawn disposition", () => {
  test("withdrawn 409 returns withdrawn disposition", async () => {
    const h = await createHarness();

    h.fakeDispatch.failWith(withdrawnError());

    const disp = await h.deliver("msg-008", {
      delivery: makeDelivery({ id: "msg-008" }),
    });
    expect(disp.accepted).toBe(false);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("withdrawn");

    expect(h.fakeDispatch.calls.filter((c) => c.method === "acceptMessageDelivery")).toHaveLength(
      1
    );

    const key = handledAttemptKey("msg-008", 1);
    expect(h.durableState.handled(key)).toBe(true);
  });
});

describe("steer mode: accepted like aside", () => {
  test("steer mode turn is accepted and returns steer in disposition", async () => {
    const h = await createHarness();
    h.fakeDispatch.respondWith(fakeResponse("msg-009", "Steer message", "steer"));
    const disp = await h.deliver("msg-009", {
      delivery: makeDelivery({ id: "msg-009", mode: "steer", body: "Steer message" }),
      content: "Steer message",
    });
    expect(disp.accepted).toBe(true);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("accepted");
    expect((result as PersonTurnAccepted).mode).toBe("steer");
  });
});

describe("gate routing: bypassesSubscriber", () => {
  test("command body (starts with /) bypasses subscriber", () => {
    expect(bypassesSubscriber({ body: "/model gpt-4", mode: "aside" })).toBe(true);
    expect(bypassesSubscriber({ body: "/help", mode: "aside" })).toBe(true);
    expect(bypassesSubscriber({ body: "/", mode: "steer" })).toBe(true);
  });

  test("btw mode bypasses subscriber", () => {
    expect(bypassesSubscriber({ body: "hello", mode: "btw" })).toBe(true);
    expect(bypassesSubscriber({ body: "/cmd", mode: "btw" })).toBe(true);
  });

  test("plain aside goes through subscriber (not bypassed)", () => {
    expect(bypassesSubscriber({ body: "hello", mode: "aside" })).toBe(false);
    expect(bypassesSubscriber({ body: "hello", mode: "steer" })).toBe(false);
  });

  test("command through subscriber is accepted (subscriber does not block commands)", async () => {
    const h = await createHarness();
    h.fakeDispatch.respondWith(fakeResponse("msg-011", "/model gpt-4"));
    const disp = await h.deliver("msg-011", {
      delivery: makeDelivery({ id: "msg-011", body: "/model gpt-4" }),
      content: "/model gpt-4",
    });
    expect(disp.accepted).toBe(true);
    const result = parseDisposition(disp.result);
    expect(result?.kind).toBe("accepted");
    expect((result as PersonTurnAccepted).body).toBe("/model gpt-4");
  });

  test("btw through subscriber is refused (isUserTurnCandidate rejects btw)", async () => {
    const h = await createHarness();
    const disp = await h.deliver("msg-010", {
      delivery: makeDelivery({ id: "msg-010", mode: "btw", body: "btw message" }),
      content: "btw message",
    });
    expect(disp.accepted).toBe(false);
    expect(h.fakeDispatch.calls).toHaveLength(0);
  });
});

describe("parseDisposition validates fields", () => {
  test("accepted requires body, mode and conversation", () => {
    expect(
      parseDisposition({
        kind: "accepted",
        messageId: "m",
        body: "b",
        mode: "aside",
        conversation: "c",
      })
    ).not.toBeUndefined();
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", mode: "aside", conversation: "c" })
    ).toBeUndefined();
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", body: "b", conversation: "c" })
    ).toBeUndefined();
    expect(
      parseDisposition({ kind: "accepted", messageId: "m", body: "b", mode: "aside" })
    ).toBeUndefined();
  });

  test("withdrawn requires messageId", () => {
    expect(parseDisposition({ kind: "withdrawn", messageId: "m" })).not.toBeUndefined();
    expect(parseDisposition({ kind: "withdrawn" })).toBeUndefined();
  });

  test("null and undefined return undefined", () => {
    expect(parseDisposition(null)).toBeUndefined();
    expect(parseDisposition(undefined)).toBeUndefined();
  });

  test("unknown kind returns undefined", () => {
    expect(parseDisposition({ kind: "unknown", messageId: "m" })).toBeUndefined();
  });
});

describe("non-person guard: missing source or actor", () => {
  test("missing envelope source returns refused", async () => {
    const h = await createHarness();
    const disp = await h.deliver("msg-013", {
      envelopeSource: undefined,
      delivery: makeDelivery({ id: "msg-013" }),
    });
    expect(disp.accepted).toBe(false);
    expect(h.fakeDispatch.calls).toHaveLength(0);
  });

  test("non-user actor returns refused", async () => {
    const h = await createHarness();
    const disp = await h.deliver("msg-014", {
      actor: { kind: "agent" },
      delivery: makeDelivery({ id: "msg-014" }),
    });
    expect(disp.accepted).toBe(false);
    expect(h.fakeDispatch.calls).toHaveLength(0);
  });
});

describe("stop: generation replacement prevents delivery", () => {
  test("re-registration raises generation and old subscriber refuses", async () => {
    const h = await createHarness();

    h.fakeDispatch.respondWith(fakeResponse("msg-015", "Before stop"));
    const d1 = await h.deliver("msg-015", {
      delivery: makeDelivery({ id: "msg-015", body: "Before stop" }),
      content: "Before stop",
    });
    expect(d1.accepted).toBe(true);

    const newGen = h.server.register({
      session: "test-session",
      major: 1,
      capabilities: ["turn"],
    });
    expect(newGen).toBeGreaterThan(1);

    h.state.generation = newGen;

    const conn2 = await h.client.connect("test-session");
    cleanups.push(async () => conn2.close());
    conn2.onEvent(
      createSubscriberHandler({
        session: "test-session",
        hostAbi: h.client,
        dispatch: async () => h.fakeDispatch as unknown as DispatchClient,
        state: h.state,
      })
    );
    await conn2.subscribe();

    const d2 = await h.deliver("msg-016", {
      delivery: makeDelivery({ id: "msg-016", body: "After stop" }),
      content: "After stop",
      generation: 1,
    });
    expect(d2.accepted).toBe(false);
    const result = parseDisposition(d2.result);
    expect(result?.kind).toBe("refused");
  });
});

describe("retained acceptance file lifecycle", () => {
  test("file is created on first accept and removed after forget", async () => {
    const stateDir = await createStateDir();
    const retained = fileBackedRetained(stateDir);
    const delivery = makeDelivery({ id: "msg-017", attempt: 1 });

    const r1 = await retained.request(delivery);
    expect(r1).toBeUndefined();

    const r2 = await retained.request(delivery, () => ({ key: "proof-001" }));
    expect(r2).not.toBeUndefined();
    expect(r2?.key).toBe("proof-001");

    const filePath = join(stateDir, "retained-acceptance", "msg-017_1.json");
    const content = await readFile(filePath, "utf8");
    expect(JSON.parse(content).key).toBe("proof-001");

    const r3 = await retained.request(delivery);
    expect(r3?.key).toBe("proof-001");

    await retained.forget(delivery);
    const r4 = await retained.request(delivery);
    expect(r4).toBeUndefined();
  });
});
