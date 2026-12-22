import { expect, test } from "bun:test";
import { once } from "node:events";
import { mkdirSync } from "node:fs";
import { createServer, type Server, type Socket } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { socketUrl } from "../harness-postgres";
import { databaseAddress, splitDatabaseUrl, withDatabase, withTcpAddress } from "../pg-url";
import { rowLimit, runBounded } from "./bounded-subprocess";

/** The directory the libpq socket row's sink listens in, under the row's own: its space and `+`
 *  are what `socketUrl` must encode and libpq must decode back to the path. */
const socketDirectory = "socket +dir";
/** The sink's socket file in it, the one libpq dials for the URL's port. */
const sinkSocket = ".s.PGSQL.5432";
/** The rows' directories go under TMPDIR when the sink's socket path fits there and under /tmp
 *  otherwise, which says so (`socketRoot`): `socketUrl` refuses a path past the 107 bytes a socket
 *  path holds on Linux, as libpq does (`socketPathRefusal`), and a directory holding a comma, and a
 *  TMPDIR can be long or hold one. The maker names a directory <prefix>-XXXXXX; the socket goes
 *  under one made with no suffix. */
const prefix = "pg-url";
const scratch = temporaryDirectories(prefix, {
  root: socketRoot("pg-url.test.ts's libpq sink", (root) =>
    root.includes(",")
      ? `${root} holds a comma, which socketUrl refuses`
      : socketPathRefusal(join(root, `${prefix}-XXXXXX`, socketDirectory, sinkSocket))
  ),
});
const psql = hostTool("psql");
const noPsql = psql === null;
if (noPsql) {
  console.warn(`Skipped the libpq connection rows in ${import.meta.path}: this host has no psql.`);
}
const credentials = "te%73t%20user:not-a-secret%40%2F%25";
const options = "sslmode=disable&application_name=a%3Db+c&options=-c%20statement_timeout%3D1000";

const routeOverrides =
  "host=%2Fsocket%20directory&ho%73t=%2Fother&port=5432&po%72t=5433&" +
  "hostaddr=192.0.2.1&host%61ddr=192.0.2.2";

for (const hosts of ["", "db.example.test:5439", "[::1]:5439"]) {
  test(`a database change preserves identity and options (${hosts || "socket"})`, () => {
    const query = hosts === "" ? `host=%2Fsocket%20%2Bdir&port=5433&${options}` : options;
    const url = `postgresql://${credentials}@${hosts}/old%20db?${query}`;
    expect(withDatabase(url, "pair db/+%?")).toBe(
      `postgresql://${credentials}@${hosts}/pair%20db%2F%2B%25%3F?${query}`
    );
    expect(splitDatabaseUrl(withDatabase(url, "postgres")).password).toBe("not-a-secret@/%");
  });
}

test("a new database replaces every query dbname override without changing other bytes", () => {
  expect(
    withDatabase(
      `postgres://${credentials}@/old?dbname=wrong&host=%2Fs&db%6Eame=other&${options}`,
      "own"
    )
  ).toBe(`postgres://${credentials}@/own?host=%2Fs&${options}`);
  expect(withDatabase("postgres://user@/old?dbname=wrong", "postgres")).toBe(
    "postgres://user@/postgres"
  );
  expect(withDatabase("postgres://user@db.test", "postgres")).toBe(
    "postgres://user@db.test/postgres"
  );
  expect(() => withDatabase("postgres://user@db.test/old", "")).toThrow("needs a database name");
});

test("the upstream socket is the query host's literal directory and query port", () => {
  const url = socketUrl("tester", "dispatch", "/socket +directory");
  expect(databaseAddress(url)).toEqual({ path: "/socket +directory/.s.PGSQL.5432" });
  expect(databaseAddress(`${url}&ho%73t=%2Fother%20%2Bdirectory&po%72t=5433`)).toEqual({
    path: "/other +directory/.s.PGSQL.5433",
  });
});

test.each([
  ["postgres://tester@db.test:5439/dispatch", { host: "db.test", port: 5439 }],
  ["postgres://tester@[::1]:5439/dispatch", { host: "::1", port: 5439 }],
  ["postgres://tester@db.test/dispatch", { host: "db.test", port: 5432 }],
  ["postgres://tester@old:5439/dispatch?host=new&port=5433", { host: "new", port: 5433 }],
  ["postgres://tester@%2Fsocket%20dir:5433/dispatch", { path: "/socket dir/.s.PGSQL.5433" }],
])("the upstream follows the URL's address: %s", (url, address) => {
  expect(databaseAddress(url as string)).toEqual(address);
});

for (const hosts of ["", "db.example.test:5439", "[::1]:5439"]) {
  test(`a relay address removes all route overrides (${hosts || "socket"})`, () => {
    const url = `postgres://${credentials}@${hosts}/old%20db?${routeOverrides}&${options}`;
    const relay = withTcpAddress(url, "127.0.0.1", 5434);
    expect(relay).toBe(`postgres://${credentials}@127.0.0.1:5434/old%20db?${options}`);
    expect(databaseAddress(relay)).toEqual({ host: "127.0.0.1", port: 5434 });
  });
}

test("an all-routing query disappears when the authority takes its place", () => {
  expect(withTcpAddress("postgres://user@/db?host=%2Fs&port=5432&hostaddr=", "::1", 5434)).toBe(
    "postgres://user@[::1]:5434/db"
  );
});

test.each([
  ["postgres://user:not-a-secret@/db", "names no host"],
  ["postgres://user:not-a-secret@one,two/db", "names more than one host"],
  ["postgres://user:not-a-secret@/db?host=%2Fs%2Ct", "names more than one host"],
  ["postgres://user:not-a-secret@one:bad/db", "its port is no number"],
  ["postgres://user:not-a-secret@one:65536/db", "its port is no number"],
  ["postgres://user:not-a-secret@one/db?hostaddr=192.0.2.1", "names a hostaddr"],
  ["postgres://user:not-a-secret@/db?host=%00", "its query string's host holds a %"],
])("an unusable upstream is refused without its URL: %s", (url, fault) => {
  try {
    databaseAddress(url);
    throw new Error("accepted an unusable upstream");
  } catch (error) {
    expect((error as Error).message).toContain(fault);
    expect((error as Error).message).not.toContain("not-a-secret");
    expect((error as Error).message).not.toContain(url);
  }
});

// Keep the existing split's refusal boundary when reading or rewriting a URL. Its shared
// corpus remains untouched: the shell, Python and TypeScript password split still own it.
const corpus = (await Bun.file(
  new URL("../../../envoy/scripts/fixtures/pg-url.json", import.meta.url)
).json()) as {
  accepted: { url: string; password: string | null }[];
  refused: { url: string; fault: string }[];
};
test.each(corpus.accepted)("rewriting keeps the corpus password: $url", ({ url, password }) => {
  for (const rewritten of [withDatabase(url, "own"), withTcpAddress(url, "127.0.0.1", 5434)]) {
    expect(splitDatabaseUrl(rewritten).password).toBe(password ?? undefined);
  }
});
test.each(corpus.refused)("rewriting keeps the shared corpus refusal: $url", ({ url, fault }) => {
  const message = `refused a Postgres URL: ${fault} (the URL is not printed)`;
  expect(() => databaseAddress(url)).toThrow(message);
  expect(() => withDatabase(url, "own")).toThrow(message);
  expect(() => withTcpAddress(url, "127.0.0.1", 5434)).toThrow(message);
});

/** A connection destination, not a PostgreSQL substitute: libpq's own parser must reach this
 *  socket and send the named user/database/options. End at startup, before authentication or
 *  queries; a real PostgreSQL run of the pair and relay is still required. */
async function startupSink(path?: string) {
  const startups: Record<string, string>[] = [];
  const clients: Socket[] = [];
  const server = createServer((client) => {
    clients.push(client);
    let pending = Buffer.alloc(0);
    client.on("error", () => {});
    client.on("data", (chunk: Buffer) => {
      pending = Buffer.concat([pending, chunk]);
      while (pending.length >= 8) {
        const length = pending.readInt32BE(0);
        if (pending.length < length) return;
        const packet = pending.subarray(0, length);
        pending = pending.subarray(length);
        if (length === 8) {
          client.write("N");
          continue;
        }
        const words = packet.subarray(8, -1).toString().split("\0");
        const parameters: Record<string, string> = {};
        for (let index = 0; index + 1 < words.length; index += 2) {
          parameters[words[index]] = words[index + 1];
        }
        startups.push(parameters);
        client.end();
      }
    });
  });
  if (path === undefined) server.listen(0, "127.0.0.1");
  else server.listen(path);
  await once(server, "listening");
  return {
    startups,
    port: tcpPort(server),
    async stop() {
      for (const client of clients) client.destroy();
      const closed = Promise.withResolvers<void>();
      server.close(() => closed.resolve());
      await closed.promise;
    },
  };
}

function tcpPort(server: Server): number {
  const address = server.address();
  return typeof address === "object" && address !== null ? address.port : 0;
}

async function connectLibpq(url: string) {
  if (psql === null) throw new Error("this host has no psql");
  const split = splitDatabaseUrl(url);
  const result = await runBounded({
    argv: [psql, split.url, "-X", "-w", "-c", "select 1"],
    bound: "short",
    env: {
      PATH: process.env.PATH ?? "",
      HOME: scratch("psql-home"),
      TMPDIR: tmpdir(),
      PGCONNECT_TIMEOUT: "5",
      ...(split.password === undefined ? {} : { PGPASSWORD: split.password }),
    },
    from: import.meta.url,
  });
  // The destination closes after startup, so libpq must fail there, not hang waiting for a DB.
  expect(result.code).not.toBe(0);
  return result;
}

for (const transport of ["socket", "tcp"] as const) {
  test.skipIf(noPsql)(
    `libpq reaches the ${transport} destination with the changed database and encoded names`,
    async () => {
      const directory = join(scratch(), socketDirectory);
      mkdirSync(directory);
      const sink = await startupSink(
        transport === "socket" ? join(directory, sinkSocket) : undefined
      );
      try {
        const url =
          transport === "socket"
            ? socketUrl(credentials, "old%20db", directory)
            : `postgres://${credentials}@127.0.0.1:${sink.port}/old%20db?sslmode=disable`;
        await connectLibpq(
          withDatabase(`${url}&dbname=wrong&application_name=a%3Db`, "pair db/+%?")
        );
        expect(sink.startups).toEqual([
          expect.objectContaining({
            user: "test user",
            database: "pair db/+%?",
            application_name: "a=b",
          }),
        ]);
      } finally {
        await sink.stop();
      }
    },
    rowLimit("short")
  );
}

for (const transport of ["socket", "tcp"] as const) {
  test.skipIf(noPsql)(
    `libpq cannot bypass the relay TCP address through a ${transport} URL's query overrides`,
    async () => {
      const relay = await startupSink();
      try {
        const hosts = transport === "socket" ? "" : "old.example.test:5439";
        const url = `postgres://${credentials}@${hosts}/old%20db?${routeOverrides}&${options}`;
        await connectLibpq(withTcpAddress(url, "127.0.0.1", relay.port));
        expect(relay.startups).toEqual([
          expect.objectContaining({
            user: "test user",
            database: "old db",
            application_name: "a=b+c",
          }),
        ]);
      } finally {
        await relay.stop();
      }
    },
    rowLimit("short")
  );
}
