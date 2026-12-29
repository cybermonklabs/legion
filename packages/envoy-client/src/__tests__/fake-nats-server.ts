import { randomBytes } from "node:crypto";
import type { Socket } from "bun";

export type FakeNatsBehaviour =
  | "refuse"
  | "refuse-authorization"
  | "close"
  | "close-after-connect"
  | "exceeded-after-connect"
  | "silent"
  | "hold"
  | "serve"
  | "gated-serve"
  | { readonly refusal: string };

export interface FakeNatsServer {
  readonly url: string;
  readonly port: number;
  connections(): number;
  opened(count: number): Promise<void>;
  answer(): void;
  dropAll(): void;
  stop(): void;
}

interface ConnectionState {
  behaviour: FakeNatsBehaviour;
  buffered: string;
}

function infoLine(port: number, extra: Record<string, unknown> = {}): string {
  return `INFO ${JSON.stringify({ server_id: "FAKE", server_name: "fake", version: "2.10.0", proto: 1, go: "go1", host: "127.0.0.1", port, headers: true, max_payload: 1048576, ...extra })}\r\n`;
}

export function startFakeNats(
  behaviour: (n: number) => FakeNatsBehaviour,
  at: { readonly hostname?: string; readonly port?: number } = {}
): FakeNatsServer {
  let count = 0;
  const open = new Set<Socket<ConnectionState>>();
  const gated = new Set<Socket<ConnectionState>>();
  const waiting: { readonly count: number; readonly reached: () => void }[] = [];
  const server = Bun.listen<ConnectionState>({
    hostname: at.hostname ?? "127.0.0.1",
    port: at.port ?? 0,
    socket: {
      open(socket) {
        const chosen = behaviour(count);
        count += 1;
        socket.data = { behaviour: chosen, buffered: "" };
        open.add(socket);
        const hello = infoLine(server.port);
        if (typeof chosen === "object") socket.write(hello);
        switch (chosen) {
          case "refuse":
            socket.write(`${hello}-ERR 'Authentication Timeout'\r\n`);
            socket.end();
            break;
          case "refuse-authorization":
            socket.write(`${hello}-ERR 'Authorization Violation'\r\n`);
            socket.end();
            break;
          case "close":
            socket.write(hello);
            socket.end();
            break;
          case "silent":
            break;
          case "hold":
          case "serve":
          case "close-after-connect":
          case "exceeded-after-connect":
            socket.write(hello);
            break;
          case "gated-serve":
            gated.add(socket);
            break;
        }
        for (const waiter of waiting.filter((one) => one.count <= count)) {
          waiting.splice(waiting.indexOf(waiter), 1);
          waiter.reached();
        }
      },
      data(socket, data) {
        const { behaviour } = socket.data;
        const reads =
          behaviour === "serve" ||
          behaviour === "gated-serve" ||
          behaviour === "close-after-connect" ||
          behaviour === "exceeded-after-connect" ||
          typeof behaviour === "object";
        if (!reads) return;
        socket.data.buffered += data.toString();
        for (
          let end = socket.data.buffered.indexOf("\r\n");
          end !== -1;
          end = socket.data.buffered.indexOf("\r\n")
        ) {
          const line = socket.data.buffered.slice(0, end);
          socket.data.buffered = socket.data.buffered.slice(end + 2);
          if (line !== "PING") continue;
          if (behaviour === "close-after-connect") {
            socket.end();
            return;
          }
          if (behaviour === "exceeded-after-connect" || typeof behaviour === "object") {
            const refusal =
              typeof behaviour === "object" ? behaviour.refusal : "Maximum Connections Exceeded";
            socket.write(`-ERR '${refusal}'\r\n`);
            socket.end();
            return;
          }
          socket.write("PONG\r\n");
        }
      },
      close(socket) {
        open.delete(socket);
        gated.delete(socket);
      },
    },
  });
  return {
    url: `nats://127.0.0.1:${server.port}`,
    port: server.port,
    connections: () => count,
    opened: (wanted) => {
      if (count >= wanted) return Promise.resolve();
      const { promise, resolve } = Promise.withResolvers<void>();
      waiting.push({ count: wanted, reached: resolve });
      return promise;
    },
    answer: () => {
      for (const socket of gated) socket.write(infoLine(server.port));
      gated.clear();
    },
    dropAll: () => {
      for (const socket of open) socket.end();
    },
    stop: () => {
      for (const socket of open) socket.end();
      server.stop(true);
    },
  };
}

export interface AuthHubAnswer {
  readonly name: string;
  readonly at: number;
  readonly admitted: boolean;
  readonly token: number;
}

export interface AuthHub {
  readonly url: string;
  readonly answered: readonly AuthHubAnswer[];
  connects(): number;
  refuseAndDrop(): void;
  admit(): void;
  stop(): void;
}

interface AuthHubSocket {
  buffered: string;
  name: string;
  token: string;
  decided: boolean;
}

const TLS_HANDSHAKE = 0x16;

export function startAuthHub(
  withNonce = true,
  info: Readonly<Record<string, unknown>> = {}
): AuthHub {
  let admitting = true;
  const answered: AuthHubAnswer[] = [];
  const admitted = new Set<Socket<AuthHubSocket>>();
  const tokens: string[] = [];
  let connects = 0;
  const decoder = new TextDecoder();
  const server = Bun.listen<AuthHubSocket>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        socket.data = { buffered: "", name: "", token: "", decided: false };
        socket.write(
          infoLine(server.port, {
            ...(withNonce ? { nonce: randomBytes(12).toString("base64url") } : {}),
            ...info,
          })
        );
      },
      data(socket, chunk) {
        const state = socket.data;
        if (state.buffered === "" && chunk[0] === TLS_HANDSHAKE) {
          socket.end();
          return;
        }
        state.buffered += decoder.decode(chunk);
        let end = state.buffered.indexOf("\r\n");
        while (end >= 0) {
          const line = state.buffered.slice(0, end);
          state.buffered = state.buffered.slice(end + 2);
          end = state.buffered.indexOf("\r\n");
          if (line.startsWith("CONNECT ")) {
            connects += 1;
            const fields: unknown = JSON.parse(line.slice("CONNECT ".length));
            if (fields !== null && typeof fields === "object" && "name" in fields) {
              state.name = String(fields.name);
            }
            if (fields !== null && typeof fields === "object" && "auth_token" in fields) {
              state.token = String(fields.auth_token);
            }
          } else if (line === "PING") {
            if (state.decided) {
              socket.write("PONG\r\n");
              continue;
            }
            state.decided = true;
            if (state.token !== "" && !tokens.includes(state.token)) tokens.push(state.token);
            answered.push({
              name: state.name,
              at: Date.now(),
              admitted: admitting,
              token: tokens.indexOf(state.token) + 1,
            });
            if (admitting) {
              admitted.add(socket);
              socket.write("PONG\r\n");
            } else {
              socket.write("-ERR 'Authorization Violation'\r\n");
              socket.end();
            }
          }
        }
      },
      close(socket) {
        admitted.delete(socket);
      },
    },
  });
  return {
    url: `nats://127.0.0.1:${server.port}`,
    answered,
    connects: () => connects,
    refuseAndDrop() {
      admitting = false;
      for (const socket of admitted) socket.end();
    },
    admit() {
      admitting = true;
    },
    stop() {
      server.stop(true);
    },
  };
}
