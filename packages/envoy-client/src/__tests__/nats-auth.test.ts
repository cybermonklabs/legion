import { afterAll, beforeAll, describe, expect, setDefaultTimeout, test } from "bun:test";
import { HANG_GUARD_MS } from "@legion/test-fixtures/hang-guard";
import { nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import {
  NATS_START_HOOK_MS,
  NATS_STOP_HOOK_MS,
  natsHookDeadline,
  natsServer,
  useNatsServerDirectory,
} from "../../test/nats-server";
import { natsAuthOptions } from "../nats-auth";
import type { NatsCredential } from "../nats-credential";

setDefaultTimeout(HANG_GUARD_MS);

const serverDirectory = useNatsServerDirectory();

function createUser(): { readonly seed: string; readonly publicKey: string } {
  const user = nkeys.createUser();
  return { seed: new TextDecoder().decode(user.getSeed()), publicKey: user.getPublicKey() };
}

const seedOf = (value: string, source = "the test's seed"): NatsCredential => ({
  kind: "seed",
  seed: { value, source },
});

async function connectWith(url: string, credential: NatsCredential) {
  const connection = await connect({
    servers: [url],
    name: "nats-auth-test",
    ...natsAuthOptions(credential),
    reconnect: false,
  });
  await connection.flush();
  return connection;
}

async function settleAll(steps: readonly Promise<void>[]): Promise<void> {
  const failures = (await Promise.allSettled(steps)).flatMap((step) =>
    step.status === "rejected"
      ? [step.reason instanceof Error ? step.reason.message : String(step.reason)]
      : []
  );
  if (failures.length > 0) throw new Error(failures.join("; "));
}

describe.skipIf(process.env["LEGION_E2E"] !== "1")("natsAuthOptions against a real NATS", () => {
  const user = createUser();
  const open = natsServer(serverDirectory);
  const authorized = natsServer(serverDirectory, user.publicKey);

  beforeAll(async () => {
    const deadline = natsHookDeadline(NATS_START_HOOK_MS);
    await settleAll([open.start(deadline), authorized.start(deadline)]);
  }, NATS_START_HOOK_MS);
  afterAll(async () => {
    const deadline = natsHookDeadline(NATS_STOP_HOOK_MS);
    await settleAll([open.stop(deadline), authorized.stop(deadline)]);
  }, NATS_STOP_HOOK_MS);

  // If this test fails because it is brittle, delete it.
  test("with no seed, connects to a server that asks for no credential", async () => {
    const connection = await connectWith(open.url, { kind: "none" });
    await connection.close();
  });

  // If this test fails because it is brittle, delete it.
  test("with the user's seed, connects to a server that requires it", async () => {
    const connection = await connectWith(authorized.url, seedOf(user.seed));
    await connection.close();
  });

  // If this test fails because it is brittle, delete it.
  test("with no seed, is refused by a server that requires one", async () => {
    await expect(connectWith(authorized.url, { kind: "none" })).rejects.toThrow(/authorization violation/i);
  });
});

describe("natsAuthOptions", () => {
  const user = createUser();

  // If this test fails because it is brittle, delete it.
  test("authenticates with a seed resolved elsewhere, and names its source when it is no user seed", () => {
    const source = "envoy.natsSeed in /tmp/envoy.json";
    expect(natsAuthOptions({ kind: "seed", seed: { value: user.seed, source } })).toHaveProperty(
      "authenticator"
    );
    expect(() => natsAuthOptions({ kind: "seed", seed: { value: "hunter2", source } })).toThrow(
      "envoy.natsSeed in /tmp/envoy.json does not hold a valid nkey seed"
    );
  });

  // If this test fails because it is brittle, delete it.
  test("refuses an unusable seed naming its source, never its value", () => {
    const account = new TextDecoder().decode(nkeys.createAccount().getSeed());
    for (const [value, message] of [
      ["SUNOTASEED", "the test's seed does not hold a valid nkey seed"],
      [account, "the test's seed holds an nkey seed that is not a user's"],
    ] as const) {
      let thrown: unknown;
      try {
        natsAuthOptions(seedOf(value));
      } catch (error) {
        thrown = error;
      }
      if (!(thrown instanceof Error)) throw new Error("an unusable seed was accepted");
      expect(thrown.message).toContain(message);
      expect(thrown.message).not.toContain(value);
    }
  });
});
