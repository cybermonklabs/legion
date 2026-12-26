import { afterAll, describe, expect, test } from "bun:test";
import { randomBytes, randomInt } from "node:crypto";
import dns from "node:dns";
import { settled, until } from "@legion/test-fixtures/wait";
import { errors, nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { LoggableError, natsFailureReason } from "../errors";
import { natsDialedAddress, natsDialFailure, natsServersForLog } from "../nats-connection";
import { holdNatsTimers } from "./held-nats-timers";

const userinfo = (...parts: string[]) => `${parts.join(":")}@`;
const canary = () => `canary${randomBytes(4).toString("hex")}`;
const sixDigits = () => String(randomInt(100000, 1000000));

let resolverAsked: string[] = [];

function unresolved(syscall: string) {
  return (hostname: string, ...rest: unknown[]) => {
    resolverAsked.push(`${syscall} ${hostname}`);
    const callback = rest.at(-1);
    if (typeof callback !== "function") throw new Error(`${syscall} was called with no callback`);
    const error = Object.assign(new Error(`${syscall} ENOTFOUND ${hostname}`), {
      name: "DNSException",
      code: "ENOTFOUND",
      syscall,
      hostname,
      errno: 4,
    });
    process.nextTick(() => callback(error));
  };
}

async function realFailure(server: string): Promise<unknown> {
  const real = { lookup: dns.lookup, resolve4: dns.resolve4, resolve6: dns.resolve6 };
  resolverAsked = [];
  Object.assign(dns, {
    lookup: unresolved("getaddrinfo"),
    resolve4: unresolved("queryA"),
    resolve6: unresolved("queryAaaa"),
  });
  try {
    const connection = await connect({ servers: [server], reconnect: false, timeout: 5_000 });
    await connection.close();
  } catch (error) {
    return error;
  } finally {
    Object.assign(dns, real);
  }
  throw new Error(`${server} connected, which this row needs it not to`);
}

const carried = (error: unknown) =>
  `${error instanceof Error ? error.message : String(error)} ${String((error as { input?: unknown }).input ?? "")}`.toLowerCase();

const failureLine = (error: unknown) =>
  natsDialFailure(natsServersForLog("ENVOY_NATS_URL", 1), error, "no credential");

const CODE_REASON = /^(?:[a-z]+ )?[A-Za-z][A-Za-z0-9_]*$/;

describe("a failed dial's line holds no part of the server", () => {
  const seed = new TextDecoder().decode(nkeys.createUser().getSeed());
  const tokens = {
    backslash: canary(),
    comma: canary(),
    percent: canary(),
    unicode: canary(),
    slash: canary(),
    special: `Xk3pQ9vT2mL8wR5n${randomBytes(3).toString("hex")}`,
    specialHyphen: `Xk3pQ9vT-2mL8wR5n${randomBytes(3).toString("hex")}`,
    lower: `ahth4eiquaiv8ohg${randomBytes(2).toString("hex")}`,
    split: `k7wq2m9x${randomBytes(2).toString("hex")}`,
  };
  const digits = {
    ipv4: sixDigits(),
    loopback: sixDigits(),
    second: sixDigits(),
    ipv6: sixDigits(),
  };
  const mixed = `Xk3pQ9vT2mL8wR5n${randomBytes(3).toString("hex")}`;
  const hyphenated = `Xk3pQ9vT-2mL8wR5n${randomBytes(3).toString("hex")}`;
  const unicodeHost = (scheme: string) => `${scheme}Grüße${tokens.unicode}Secret:4222`;
  const unicodeSecrets = [
    `grüße${tokens.unicode}secret`,
    new URL(`http://Grüße${tokens.unicode}Secret`).hostname,
  ];
  const aName = ["getaddrinfo"];
  const anAddress: readonly string[] = [];
  const rows: [
    label: string,
    server: string,
    secrets: readonly string[],
    resolved: readonly string[],
  ][] = [
    [
      "a backslash in the user info",
      `nats://${userinfo(`${tokens.backslash}\\en`)}127.0.0.1:4222`,
      [tokens.backslash],
      aName,
    ],
    [
      "a comma list in one entry, a token in the second",
      `nats://a.example:4222,nats://${userinfo(`${tokens.comma}/x`)}127.0.0.1:4222`,
      [tokens.comma],
      aName,
    ],
    [
      "a comma list in one entry, a seed in the second",
      `nats://a.example:4222,nats://${seed}:4222`,
      [seed],
      aName,
    ],
    [
      "a percent escape in the user info",
      `nats://${userinfo(`${tokens.percent}%41/x`)}127.0.0.1:4222`,
      [tokens.percent],
      aName,
    ],
    ["a Unicode name", unicodeHost("nats://"), unicodeSecrets, aName],
    [
      "a token holding an unencoded /",
      `nats://${userinfo(`${tokens.slash}/def+gh==`)}127.0.0.1:4222`,
      [tokens.slash],
      aName,
    ],
    ["an nkey seed pasted as the server", `nats://${seed}:4222`, [seed], aName],
    ["a mixed-case token pasted as the server", `nats://${mixed}:4222`, [mixed], aName],
    [
      "a hyphenated mixed-case token pasted as the server",
      `nats://${hyphenated}:4222`,
      [hyphenated],
      aName,
    ],
    [
      "a password's six digits on an IP host",
      `nats://${userinfo("user", `${digits.ipv4}abc`)}10.0.0.5:4222`,
      [digits.ipv4],
      anAddress,
    ],
    [
      "a password's six digits on the loopback",
      `nats://${userinfo("user", `${digits.loopback}abc`)}127.0.0.1:4222`,
      [digits.loopback],
      anAddress,
    ],
    [
      "a password's six digits after its second `:`",
      `nats://${userinfo("user", "abc", `${digits.second}x`)}10.0.0.5:4222`,
      [digits.second],
      anAddress,
    ],
    [
      "a password's six digits after a `]:`, before an IPv6 host",
      `nats://${userinfo("user", `pw]:${digits.ipv6}`)}[2001:db8::1]:4222`,
      [digits.ipv6],
      anAddress,
    ],
    ["a token under http://", `http://${tokens.special}:4222`, [tokens.special], aName],
    ["a token under https://", `https://${tokens.special}:4222`, [tokens.special], aName],
    ["a one-case token pasted as the server", `nats://${tokens.lower}:4222`, [tokens.lower], aName],
    [
      "the first half of a token ENVOY_NATS_URL split at its comma",
      `nats://${tokens.split}`,
      [tokens.split],
      aName,
    ],
  ];
  test.each(rows)("%s", async (_, server, secrets, resolved) => {
    const error = await realFailure(server);
    expect(resolverAsked.map((asked) => asked.split(" ")[0]).sort()).toEqual([...resolved]);
    expect(secrets.some((secret) => carried(error).includes(secret.toLowerCase()))).toBe(true);
    const reason = natsFailureReason(error);
    expect(reason).toMatch(CODE_REASON);
    const line = failureLine(error);
    expect(line).toBe(
      `could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: ${reason}`
    );
    for (const secret of secrets) expect(line.toLowerCase()).not.toContain(secret.toLowerCase());
  });

  // nats.js 3's Node transport refuses a websocket server before it reads it (transport-node's
  // `connect`, which names `wsconnect` instead), so no part of such a server reaches its error.
  const websocketRows: [label: string, server: string, secrets: readonly string[]][] = [
    [
      "a token under ws:// is refused before nats.js reads it, and logs none of it",
      `ws://${tokens.special}:4222`,
      [tokens.special],
    ],
    [
      "a token under wss:// is refused before nats.js reads it, and logs none of it",
      `wss://${tokens.special}:4222`,
      [tokens.special],
    ],
    [
      "a token under WS:// is refused before nats.js reads it, and logs none of it",
      `WS://${tokens.special}:4222`,
      [tokens.special],
    ],
    [
      "a token under ws:// with no port is refused before nats.js reads it, and logs none of it",
      `ws://${tokens.special}`,
      [tokens.special],
    ],
    [
      "a hyphenated token under wss:// is refused before nats.js reads it, and logs none of it",
      `wss://${tokens.specialHyphen}:4222`,
      [tokens.specialHyphen],
    ],
    [
      "a Unicode name under ws:// is refused before nats.js reads it, and logs none of it",
      unicodeHost("ws://"),
      unicodeSecrets,
    ],
  ];
  test.each(websocketRows)("%s", async (_, server, secrets) => {
    const error = await realFailure(server);
    expect(error).toBeInstanceOf(Error);
    expect((error as Error).name).toBe("InvalidArgumentError");
    expect(resolverAsked).toEqual([]);
    for (const secret of secrets) expect(carried(error)).not.toContain(secret.toLowerCase());
    const line = failureLine(error);
    expect(line).toBe(
      "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: 'servers' node client doesn't support websockets, use the 'wsconnect' function instead"
    );
  });
});

let muteConnections = 0;
const mute = Bun.listen({
  hostname: "127.0.0.1",
  port: 0,
  socket: {
    open() {
      muteConnections += 1;
    },
    data() {},
  },
});

function refusingPeer(answer: (connect: string) => string) {
  return Bun.listen({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.write(
          'INFO {"server_id":"x","version":"2.10.0","proto":1,"nonce":"abc","max_payload":1048576}\r\n'
        );
      },
      data(socket, data) {
        const sent = String(data).match(/CONNECT (\{.*\})/);
        if (sent?.[1] !== undefined) socket.write(`-ERR ${answer(sent[1])}\r\n`);
      },
    },
  });
}
const peers: { stop(closeActive?: boolean): void }[] = [mute];
afterAll(() => {
  for (const peer of peers) peer.stop(true);
});

async function refusedBy(answer: (connect: string) => string, token: string): Promise<unknown> {
  const peer = refusingPeer(answer);
  peers.push(peer);
  try {
    const connection = await connect({
      servers: `nats://127.0.0.1:${peer.port}`,
      reconnect: false,
      timeout: 3_000,
      authenticator: () => ({ auth_token: token, sig: "x" }),
    });
    await connection.close();
  } catch (error) {
    return error;
  }
  throw new Error("the peer admitted the connection, which this row needs it not to");
}

describe("a failed dial's line says why it failed", () => {
  // If this test fails because it is brittle, delete it.
  test("a server that refuses the connection: connection refused", async () => {
    const error = await realFailure("nats://127.0.0.1:1");
    expect(failureLine(error)).toBe(
      "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: connection refused"
    );
  });

  test("a server that never answers: timeout", async () => {
    const nats = holdNatsTimers();
    const before = muteConnections;
    try {
      const failing = realFailure(`nats://127.0.0.1:${mute.port}`);
      await until(
        "the dial to reach the server that never answers",
        () => muteConnections > before
      );
      nats.runOldest();
      const error = await settled("the dial once its handshake timer ran", failing);
      expect(natsFailureReason(error)).toBe("timeout");
    } finally {
      nats.release();
    }
  });

  test("a server that does not parse: ERR_INVALID_URL, and its URL is not quoted", async () => {
    const error = await realFailure(`nats://${userinfo("user", "canary-pw")}canary-host:99999`);
    expect(carried(error)).toContain("canary-pw");
    expect(natsFailureReason(error)).toBe("ERR_INVALID_URL");
    expect(failureLine(error)).not.toContain("canary");
  });

  test("a port the socket refuses: ERR_SOCKET_BAD_PORT, and not its number", async () => {
    const error = await realFailure(`nats://${userinfo("user", sixDigits())}127.0.0.1:4222`);
    expect(natsFailureReason(error)).toMatch(/^(?:[a-z]+ )?ERR_SOCKET_BAD_PORT$/);
  });

  test("a name the resolver cannot find: getaddrinfo and its code, and not the name", async () => {
    const name = `${canary()}.invalid`;
    const error = await realFailure(`nats://${name}:4222`);
    expect(resolverAsked).toContain(`getaddrinfo ${name}`);
    expect(carried(error)).toContain(name);
    expect(natsFailureReason(error)).toBe("getaddrinfo ENOTFOUND");
  });

  test("nats-server's own refusal: its fixed words", async () => {
    for (const fixed of [
      "Authorization Violation",
      "User Authentication Expired",
      "Account Authentication Expired",
      "Authentication Timeout",
    ]) {
      const error = await refusedBy(() => `'${fixed}'`, canary());
      expect(natsFailureReason(error)).toBe(fixed);
    }
  });

  test("a refusal that echoes the CONNECT: its text withheld, and no token in the line", async () => {
    const token = `CANARYTOKEN${randomBytes(6).toString("hex")}`;
    const error = await refusedBy((sent) => `'Authorization Violation ${sent}'`, token);
    expect(carried(error)).toContain(token.toLowerCase());
    expect(natsFailureReason(error)).toBe(
      "the server refused the connection (its text is withheld)"
    );
    const line = natsDialFailure(
      natsServersForLog("ENVOY_NATS_URL", 1),
      error,
      "the session's broker token"
    );
    expect(line).not.toContain(token);
  });

  // If this test fails because it is brittle, delete it.
  test("any other text a server sent: withheld, under each class nats.js gives it", () => {
    const echoed = canary();
    for (const refusal of [
      new errors.AuthorizationError(echoed),
      new errors.UserAuthenticationExpiredError(echoed),
      new errors.ProtocolError(echoed),
    ]) {
      expect(natsFailureReason(refusal)).toBe(
        "the server refused the connection (its text is withheld)"
      );
    }
    const denied = new errors.PermissionViolationError(
      `Permissions Violation for Subscription to "${echoed}"`,
      "subscription",
      echoed
    );
    expect(natsFailureReason(denied)).toBe(
      "the server refused a permission (its text is withheld)"
    );
  });

  test("any other nats.js error: its class alone, unless nats.js wrote its text in fixed words", () => {
    const tls = new errors.ConnectionError(`certificate names ${canary()}.example`);
    expect(natsFailureReason(tls)).toBe("ConnectionError (message withheld)");
    expect(natsFailureReason(new errors.ConnectionError("connection closed"))).toBe(
      "connection closed"
    );
    expect(natsFailureReason(new errors.ClosedConnectionError())).toBe("closed connection");
    expect(natsFailureReason(new errors.TimeoutError())).toBe("timeout");
  });

  test("this package's own reason: its message whole, and no cause kept", () => {
    const own = new LoggableError("NATS_AUTH is broker, but the NATS server sent no nonce to sign");
    expect(natsFailureReason(own)).toBe(
      "NATS_AUTH is broker, but the NATS server sent no nonce to sign"
    );
    expect(own.cause).toBeUndefined();
  });

  // If this test fails because it is brittle, delete it.
  test("an error of no kind it knows: its type, and its message withheld", () => {
    expect(natsFailureReason(new Error(`refused ${canary()}`))).toBe("Error (message withheld)");
    expect(natsFailureReason(new TypeError(`bad ${canary()}`))).toBe(
      "TypeError (message withheld)"
    );
    expect(natsFailureReason(`a thrown ${canary()}`)).toBe("a thrown string (message withheld)");
  });
});

describe("natsServersForLog", () => {
  // If this test fails because it is brittle, delete it.
  test("names the servers by their setting and how many it named", () => {
    expect(natsServersForLog("ENVOY_NATS_URL", 1)).toBe("the server ENVOY_NATS_URL names");
    expect(natsServersForLog("envoy.natsUrls in /home/u/envoy.json", 2)).toBe(
      "the 2 servers envoy.natsUrls in /home/u/envoy.json names"
    );
  });
});

describe("natsDialedAddress", () => {
  test("is the host and port nats.js itself dials", () => {
    expect(natsDialedAddress(`nats://${userinfo("u", "12345")}nats.example:4222`)).toEqual({
      host: "nats.example",
      port: 12345,
    });
    expect(natsDialedAddress("nats://Host.Example:4222")).toEqual({
      host: "host.example",
      port: 4222,
    });
    expect(natsDialedAddress("nats://host:99999")).toBeUndefined();
  });
});
