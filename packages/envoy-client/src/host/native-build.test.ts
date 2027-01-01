import { expect, test } from "bun:test";
import { SESSION } from "../../test/native/hub-bench";
import { type MemoryConnection, MemoryHub } from "../../test/native/memory-nats";
import { PATH_SERVERS, pathToken } from "../../test/native/path-token";
import { Timeline } from "../../test/native/role-mail-runs/timeline";
import { OtherPathError } from "../native/mail-path";
import { signInOnDemand } from "./native-build";
import { T0 } from "./records-test-fixtures";

test("a sign-in that loads on demand hears what its connection is for", async () => {
  const hub = new MemoryHub(new Timeline(T0, 30));
  const connections: MemoryConnection[] = [];
  const token = pathToken("token-1", "legacy");
  const signIn = signInOnDemand({
    env: {},
    session: SESSION,
    tokens: { trade: async () => token, held: () => token, drop: () => undefined },
    servers: PATH_SERVERS.native,
    connectionName: "host",
    warn: () => undefined,
    dial: async () => {
      const connection = hub.connect();
      connections.push(connection);
      return connection;
    },
  });
  const { signal } = new AbortController();
  await expect(signIn(signal, "session-mail")).rejects.toBeInstanceOf(OtherPathError);
  expect(connections).toHaveLength(0);
  const { connection } = await signIn(signal);
  expect(connections).toHaveLength(1);
  await connection.close();
});
