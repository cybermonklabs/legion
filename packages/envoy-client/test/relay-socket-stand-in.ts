import {
  createHash,
  createPublicKey,
  type JsonWebKeyInput,
  randomBytes,
  verify,
} from "node:crypto";
import { thumbprintOf } from "@legion/cipher-client/test/sign-ins";
import type { ServerWebSocket } from "bun";

const SUBPROTOCOL = "envoy-relay.v1";
const DELIVER_PREFIX = "notifications.envoy.deliver.";
const REPLY_WINDOW_MS = 10 * 60_000;
const MOST_SOCKETS = 4;
const MOST_SUBSCRIPTIONS = 1;
const MOST_FRAME_BYTES = 1 << 20;
const PING_EVERY_MS = 20_000;

export interface StandInToken {
  readonly value: string;
  readonly session: string;
  readonly jkt: string;
  readonly expiresAt: number;
}

export interface StandInUpgrade {
  readonly session: string;
  readonly token: string;
  readonly at: number;
  readonly status: number;
  readonly why: string;
  readonly proof: string;
}

export interface StandInFrame {
  readonly headers: Readonly<Record<string, readonly string[]>>;
  readonly data: string;
}

export interface StandInHandled {
  readonly session: string;
  readonly frame: string;
}

interface SocketData {
  readonly id: number;
  readonly session: string;
  readonly token: string;
  readonly subs: Map<number, string>;
  readonly row: number;
  readonly replies: Map<string, number>;
  ping?: ReturnType<typeof setInterval>;
}

export interface RelaySocketStandIn {
  readonly url: string;
  readonly minted: StandInToken[];
  readonly upgrades: StandInUpgrade[];
  readonly refusedSubs: {
    readonly session: string;
    readonly subject: string;
    readonly code: string;
  }[];
  readonly subs: { readonly session: string; readonly subject: string }[];
  readonly receipts: { readonly reply: string; readonly body: string }[];
  readonly refusedPublishes: string[];
  readonly handled: StandInHandled[];
  readonly malformed: string[];
  trades: "mint" | "refuse";
  tradesAsked: number;
  tokenSeconds: number;
  refuseUpgrades: number | undefined;
  refuseOwnSubject: boolean;
  sockets(session: string): number;
  deliver(session: string, frame: StandInFrame): string | undefined;
  refuseFrame(session: string): void;
  sendRaw(session: string, text: string): void;
  drop(session: string): void;
  close(code: number, reason: string, session?: string): void;
  revoke(token: string): void;
  reset(): void;
  stop(): void;
}

export function standInDeliverSubject(session: string): string {
  return `${DELIVER_PREFIX}${session}`;
}

interface ProofPart {
  readonly jwk?: unknown;
  readonly htm?: unknown;
  readonly htu?: unknown;
  readonly ath?: unknown;
}

function decoded(part: string): ProofPart {
  return JSON.parse(Buffer.from(part, "base64url").toString("utf8")) as ProofPart;
}

interface ClientFrame {
  readonly op?: unknown;
  readonly sid?: unknown;
  readonly subject?: unknown;
  readonly data?: unknown;
}

function verifiedProof(
  proof: string
): { readonly jwk: JsonWebKeyInput["key"]; readonly claims: ProofPart } | undefined {
  const [header = "", claims = "", signature = ""] = proof.split(".");
  try {
    const read = { header: decoded(header), claims: decoded(claims) };
    const jwk = read.header.jwk as JsonWebKeyInput["key"];
    const key = createPublicKey({ key: jwk, format: "jwk" });
    const signed = Buffer.from(`${header}.${claims}`);
    const raw = Buffer.from(signature, "base64url");
    if (!verify("sha256", signed, { key, dsaEncoding: "ieee-p1363" }, raw)) return undefined;
    return { jwk, claims: read.claims };
  } catch {
    return undefined;
  }
}

export interface RelaySocketStandInOptions {
  readonly routes?: (
    request: Request,
    standIn: RelaySocketStandIn
  ) => Response | undefined | Promise<Response | undefined>;
}

export function startRelaySocketStandIn(
  options: RelaySocketStandInOptions = {}
): RelaySocketStandIn {
  const minted: StandInToken[] = [];
  const revoked = new Set<string>();
  const upgrades: StandInUpgrade[] = [];
  const open = new Set<ServerWebSocket<SocketData>>();
  let nextSocket = 0;
  let row = 0;
  let origin = "";

  const refuse = (session: string, token: string, status: number, why: string): Response => {
    upgrades.push({ session, token, at: Date.now(), status, why, proof: "" });
    return new Response(why, { status });
  };

  const live = (token: string): StandInToken | undefined => {
    const held = minted.find((one) => one.value === token);
    if (held === undefined || held.expiresAt <= Date.now() || revoked.has(token)) return undefined;
    return held;
  };

  const send = (socket: ServerWebSocket<SocketData>, frame: Record<string, unknown>): void => {
    socket.send(JSON.stringify(frame));
  };

  const badFrame = (socket: ServerWebSocket<SocketData>, sid?: number): void => {
    send(socket, { op: "err", ...(sid === undefined ? {} : { sid }), code: "bad_frame" });
    socket.close(1008, "bad_frame");
  };

  const standIn: RelaySocketStandIn = {
    get url() {
      return origin;
    },
    minted,
    upgrades,
    refusedSubs: [],
    subs: [],
    receipts: [],
    refusedPublishes: [],
    handled: [],
    malformed: [],
    trades: "mint",
    tradesAsked: 0,
    tokenSeconds: 3600,
    refuseUpgrades: undefined,
    refuseOwnSubject: false,
    sockets: (session) => [...open].filter((socket) => socket.data.session === session).length,
    deliver(session, frame) {
      const subject = standInDeliverSubject(session);
      const reply = `notifications.envoy.relayreply.${randomBytes(8).toString("hex")}.${session}.${randomBytes(4).toString("hex")}`;
      let sent = false;
      for (const socket of open) {
        if (socket.data.session !== session) continue;
        for (const [sid, held] of socket.data.subs) {
          if (held !== subject) continue;
          socket.data.replies.set(reply, Date.now());
          send(socket, {
            op: "msg",
            sid,
            subject,
            reply,
            headers: frame.headers,
            data: Buffer.from(frame.data).toString("base64"),
          });
          sent = true;
        }
      }
      return sent ? reply : undefined;
    },
    refuseFrame(session) {
      for (const socket of [...open]) {
        if (socket.data.session === session) badFrame(socket);
      }
    },
    sendRaw(session, text) {
      for (const socket of open) {
        if (socket.data.session === session) socket.send(text);
      }
    },
    drop(session) {
      for (const socket of [...open]) {
        if (socket.data.session === session) socket.terminate();
      }
    },
    close(code, reason, session) {
      for (const socket of [...open]) {
        if (session === undefined || socket.data.session === session) socket.close(code, reason);
      }
    },
    revoke(token) {
      revoked.add(token);
    },
    reset() {
      row += 1;
      for (const socket of open) {
        clearInterval(socket.data.ping);
        socket.terminate();
      }
      open.clear();
      revoked.clear();
      for (const records of [
        minted,
        upgrades,
        standIn.refusedSubs,
        standIn.subs,
        standIn.receipts,
        standIn.refusedPublishes,
        standIn.handled,
        standIn.malformed,
      ]) {
        records.length = 0;
      }
      nextSocket = 0;
      standIn.trades = "mint";
      standIn.tradesAsked = 0;
      standIn.tokenSeconds = 3600;
      standIn.refuseUpgrades = undefined;
      standIn.refuseOwnSubject = false;
    },
    stop() {
      for (const socket of open) clearInterval(socket.data.ping);
      server.stop(true);
    },
  };

  const trade = async (request: Request, activeRow: number): Promise<Response> => {
    const form = new URLSearchParams(await request.text());
    if (activeRow !== row) return Response.error();
    standIn.tradesAsked += 1;
    if (standIn.trades === "refuse") {
      return Response.json(
        {
          error: "invalid_grant",
          error_description: "the broker refuses this identity a token",
        },
        { status: 400 }
      );
    }
    const proof = verifiedProof(request.headers.get("DPoP") ?? "");
    if (proof === undefined) {
      return Response.json(
        { error: "invalid_dpop_proof", error_description: "the request carries no DPoP proof" },
        { status: 400 }
      );
    }
    const value = `relay-standin-${randomBytes(16).toString("hex")}`;
    const jkt = await thumbprintOf(proof.jwk as Parameters<typeof thumbprintOf>[0]);
    if (activeRow !== row) return Response.error();
    minted.push({
      value,
      session: form.get("session") ?? "",
      jkt,
      expiresAt: Date.now() + standIn.tokenSeconds * 1000,
    });
    return Response.json({
      access_token: value,
      issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
      token_type: "DPoP",
      expires_in: standIn.tokenSeconds,
    });
  };

  const server = Bun.serve<SocketData>({
    hostname: "127.0.0.1",
    port: 0,
    async fetch(request, srv) {
      const activeRow = row;
      const url = new URL(request.url);
      const matched = /^\/v1\/sessions\/([^/]+)\/relay$/.exec(url.pathname);
      if (matched === null || request.method !== "GET") {
        const copy = request.clone() as Request;
        const answered = await options.routes?.(copy, standIn);
        if (answered !== undefined) return answered;
        if (request.method === "POST" && url.pathname === "/v1/oauth/token")
          return trade(request, activeRow);
        return new Response("not found", { status: 404 });
      }
      const session = decodeURIComponent(matched[1] ?? "");
      const authorization = request.headers.get("Authorization") ?? "";
      const token = authorization.startsWith("DPoP ") ? authorization.slice("DPoP ".length) : "";
      if (standIn.refuseUpgrades !== undefined) {
        return refuse(session, token, standIn.refuseUpgrades, "refused while the test says so");
      }
      const proof = verifiedProof(request.headers.get("DPoP") ?? "");
      const held = live(token);
      if (held === undefined) return refuse(session, token, 401, "the token is not live");
      if (proof === undefined) return refuse(session, token, 401, "the proof does not verify");
      const jkt = await thumbprintOf(proof.jwk as Parameters<typeof thumbprintOf>[0]);
      if (activeRow !== row) return Response.error();
      const ath = createHash("sha256").update(token).digest("base64url");
      const htu = `${standIn.url}/v1/sessions/${matched[1]}/relay`;
      if (
        jkt !== held.jkt ||
        proof.claims.htm !== "GET" ||
        proof.claims.htu !== htu ||
        proof.claims.ath !== ath
      ) {
        return refuse(session, token, 401, "the proof does not name this request and token");
      }
      if (held.session !== session) {
        return refuse(session, token, 403, `the token names ${held.session}, not ${session}`);
      }
      const asked = (request.headers.get("Sec-WebSocket-Protocol") ?? "")
        .split(",")
        .map((one) => one.trim());
      if (!asked.includes(SUBPROTOCOL)) {
        return refuse(session, token, 400, `the upgrade asks for no ${SUBPROTOCOL}`);
      }
      if (standIn.sockets(session) >= MOST_SOCKETS) {
        return refuse(session, token, 429, `${session} holds ${MOST_SOCKETS} sockets`);
      }
      nextSocket += 1;
      const data: SocketData = {
        id: nextSocket,
        session,
        token,
        subs: new Map(),
        replies: new Map(),
        row: activeRow,
      };
      if (srv.upgrade(request, { headers: { "Sec-WebSocket-Protocol": SUBPROTOCOL }, data })) {
        upgrades.push({
          session,
          token,
          at: Date.now(),
          status: 101,
          why: "",
          proof: request.headers.get("DPoP") ?? "",
        });
        return undefined;
      }
      return refuse(session, token, 400, "the request is no WebSocket upgrade");
    },
    websocket: {
      maxPayloadLength: MOST_FRAME_BYTES,
      open(socket) {
        if (socket.data.row !== row) {
          socket.terminate();
          return;
        }
        open.add(socket);
        socket.data.ping = setInterval(() => socket.ping(), PING_EVERY_MS);
      },
      close(socket) {
        open.delete(socket);
        clearInterval(socket.data.ping);
      },
      ping(socket, data) {
        if (socket.data.row !== row) return;
        standIn.handled.push({
          session: socket.data.session,
          frame: `ping ${data.toString("utf8")}`,
        });
      },
      message(socket, raw) {
        if (socket.data.row !== row) return;
        let frame: ClientFrame | null;
        try {
          frame = JSON.parse(String(raw)) as ClientFrame | null;
        } catch {
          standIn.malformed.push(String(raw));
          badFrame(socket);
          return;
        }
        const { session } = socket.data;
        const members = Object.keys(frame ?? {})
          .sort()
          .join(",");
        const shaped = { sub: "op,sid,subject", unsub: "op,sid", pub: "data,op,subject" }[
          String(frame?.op)
        ];
        if (members !== shaped) standIn.malformed.push(String(raw));
        const sid = Number.isInteger(frame?.sid) ? Number(frame?.sid) : undefined;
        if (frame?.op === "sub") {
          if (sid === undefined) {
            badFrame(socket);
            return;
          }
          const subject = String(frame.subject);
          standIn.handled.push({ session, frame: `sub ${sid} ${subject}` });
          if (subject !== standInDeliverSubject(session) || standIn.refuseOwnSubject) {
            standIn.refusedSubs.push({ session, subject, code: "subject_not_granted" });
            send(socket, { op: "err", sid, code: "subject_not_granted" });
            return;
          }
          if (socket.data.subs.has(sid)) {
            badFrame(socket, sid);
            return;
          }
          if (socket.data.subs.size >= MOST_SUBSCRIPTIONS) {
            standIn.refusedSubs.push({ session, subject, code: "subscription_limit" });
            send(socket, { op: "err", sid, code: "subscription_limit" });
            return;
          }
          socket.data.subs.set(sid, subject);
          standIn.subs.push({ session, subject });
          return;
        }
        if (frame?.op === "unsub") {
          if (sid === undefined) {
            badFrame(socket);
            return;
          }
          standIn.handled.push({ session, frame: `unsub ${sid}` });
          socket.data.subs.delete(sid);
          return;
        }
        if (frame?.op !== "pub") {
          badFrame(socket, sid);
          return;
        }
        const subject = String(frame.subject);
        standIn.handled.push({ session, frame: `pub ${subject}` });
        const at = socket.data.replies.get(subject);
        if (at === undefined || Date.now() - at > REPLY_WINDOW_MS) {
          standIn.refusedPublishes.push(subject);
          send(socket, { op: "err", code: "publish_not_granted" });
          return;
        }
        standIn.receipts.push({
          reply: subject,
          body: Buffer.from(String(frame.data), "base64").toString("utf8"),
        });
      },
    },
  });
  const { port } = server;
  if (port === undefined) throw new Error("the relay socket stand-in bound no port");
  origin = `http://127.0.0.1:${port}`;
  return standIn;
}
