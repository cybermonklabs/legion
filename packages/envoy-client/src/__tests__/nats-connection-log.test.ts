import { afterAll, describe, expect, test } from "bun:test";
import { randomBytes, randomInt } from "node:crypto";
import dns from "node:dns";
import { settled, until } from "@legion/test-fixtures/wait";
import { errors, nkeys } from "@nats-io/nats-core";
import { connect } from "@nats-io/transport-node";
import { LoggableError, natsFailureReason } from "../errors";
import { natsDialedAddress, natsDialFailure, natsServersForLog } from "../nats-connection";
import { holdNatsTimers } from "./held-nats-timers";

// What a log prints of a failed NATS dial: the servers by the setting that named them
// (natsServersForLog), never by their text, and why the dial failed (natsFailureReason), an
// allowlist: nats.js's fixed words, nats-server's fixed refusal, or a message this package
// composed, never the text nats.js, the runtime or a peer derived from what the servers were set to
// or from what the client sent.
//
// Each URL's user info is joined here, so the source holds no credential-bearing URL for the push
// leak check to find.
const userinfo = (...parts: string[]) => `${parts.join(":")}@`;
const canary = () => `canary${randomBytes(4).toString("hex")}`;
const sixDigits = () => String(randomInt(100000, 1000000));

/** The calls the stand-in resolver answered during the last {@link realFailure}, each as
 *  `<syscall> <name>`. */
let resolverAsked: string[] = [];

/**
 * A stand-in for node:dns's `syscall` call that answers every name as the system's resolver
 * answers one it cannot find, and keeps what it was asked. nats.js asks `lookup` (`getaddrinfo`)
 * for every address of a name before its dial (transport-node's `nodeResolveHost`), and Bun's
 * node:net asks it again for the dial itself; `resolve4` and `resolve6` (`queryA`, `queryAaaa`) are
 * stood in for too, so no lookup of a row reaches the machine's resolver. Measured on Bun 1.4.4,
 * each real answer is a DNSException `<syscall> ENOTFOUND <name>`, with that code and syscall, so
 * a stand-in's error names the server as a real one does.
 */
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

/** What real nats.js throws when it fails to connect to `server`: no server runs, so each fails
 *  at the URL parser, the resolver or the socket, and the error is nats.js's own. The resolver is
 *  the stand-in {@link unresolved}, so no row asks a DNS server and none waits on how fast the
 *  machine's DNS answers; an address is dialed for real. */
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

/** Everything nats.js's own error carries that an uncaught one prints: its message and Bun's
 *  `input`, lowercased, as a resolver lowercases the host it names. */
const carried = (error: unknown) =>
  `${error instanceof Error ? error.message : String(error)} ${String((error as { input?: unknown }).input ?? "")}`.toLowerCase();

/** The line every caller prints for a failed dial at the servers ENVOY_NATS_URL names. */
const failureLine = (error: unknown) =>
  natsDialFailure(natsServersForLog("ENVOY_NATS_URL", 1), error, "no credential");

/** A reason a log may print for a dial that failed at the transport: one code, a syscall and its
 *  code, or nats.js's fixed words of two. Nothing in it is any part of what the server was set to. */
const CODE_REASON = /^(?:[a-z]+ )?[A-Za-z][A-Za-z0-9_]*$/;

// Every spelling a red team found where nats.js dials, and its error then names, something a
// rule on the server's spelling let through (five rounds of them: `/ ? #`, `\`, commas, percent
// escapes, Unicode, mixed case, digits read as the port, hyphens, special schemes, one-case
// secrets). Each row runs real nats.js and holds first that nats.js's own error carries the
// secret, so it can fail for the leak. The line it prints is then the fixed form, the setting's
// name and a code, and holds none of the secret.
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
  // Each row names the calls the stand-in resolver must answer for its server. A server that is a
  // name is looked up by nats.js before its dial, and the lookup's failure ends the dial before
  // Bun's node:net looks it up again; one that is an address is looked up by neither. So a dial
  // that goes around the stand-in, and so reaches the machine's resolver, fails its row rather than
  // passing on a fast resolver.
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
    // B1: a special scheme lowercases and punycodes the host before any rule on its case reads it.
    ["a token under http://", `http://${tokens.special}:4222`, [tokens.special], aName],
    ["a token under https://", `https://${tokens.special}:4222`, [tokens.special], aName],
    // F6 and F5: a secret in one case, and the first half of a token split at its comma.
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

// A server that takes the connection and never sends its INFO, for a dial that times out.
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

/** A peer that speaks enough of NATS to send a nonce, and answers the CONNECT with the `-ERR`
 *  `answer` makes of the CONNECT's own text. */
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

/** What real nats.js throws when the peer `answer` makes refuses a CONNECT presenting `token`. */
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

// What an operator still reads: each error nats.js and the runtime give a failed dial, as the line
// prints it.
describe("a failed dial's line says why it failed", () => {
  test("a server that refuses the connection: connection refused", async () => {
    const error = await realFailure("nats://127.0.0.1:1");
    expect(failureLine(error)).toBe(
      "could not connect to NATS at the server ENVOY_NATS_URL names presenting no credential: connection refused"
    );
  });

  // nats.js's own handshake timer ends the dial, and nats.js arms it before it dials, so with
  // nats.js's timers held the row runs it once the dial has reached the server.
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
    // Bun keeps the URL it could not parse in the error's `input`, which an uncaught error prints.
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

  // S1: a peer that is no nats-server can fill the refusal with the CONNECT it was sent, the
  // broker token included; nats.js keeps any `-ERR` text that holds the refusal's words.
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
    // nats.js's TLS errors carry the runtime's text (node_transport.js), a certificate's names in it.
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

  test("an error of no kind it knows: its type, and its message withheld", () => {
    expect(natsFailureReason(new Error(`refused ${canary()}`))).toBe("Error (message withheld)");
    expect(natsFailureReason(new TypeError(`bad ${canary()}`))).toBe(
      "TypeError (message withheld)"
    );
    expect(natsFailureReason(`a thrown ${canary()}`)).toBe("a thrown string (message withheld)");
  });
});

describe("natsServersForLog", () => {
  test("names the servers by their setting and how many it named", () => {
    expect(natsServersForLog("ENVOY_NATS_URL", 1)).toBe("the server ENVOY_NATS_URL names");
    expect(natsServersForLog("envoy.natsUrls in /home/u/envoy.json", 2)).toBe(
      "the 2 servers envoy.natsUrls in /home/u/envoy.json names"
    );
  });
});

// The host nats.js dials, which the e2e bridge checks its upstream against.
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
