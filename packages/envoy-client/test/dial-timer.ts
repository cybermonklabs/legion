import { ProtocolHandler } from "@nats-io/nats-core/internal";

// The local port of each transport's TCP socket, so a test names the socket a timed dial used. A
// dial that fails before its socket has a port has none.
const ports = new WeakMap<object, number>();
// When each transport's dial timeout started: ProtocolHandler.dial arms it as `prepare` returns.
const armed = new WeakMap<object, number>();

type TcpSocket = { readonly localPort?: number };
type Transport = {
  dial?: (this: Transport, ...args: unknown[]) => Promise<TcpSocket>;
  close?: (this: Transport, ...args: unknown[]) => Promise<void>;
  readonly socket?: TcpSocket;
  readonly pending?: TcpSocket;
};
type Prepared = { readonly transport: object; prepare(this: Prepared): unknown };

function noteSocket(transport: object, socket: TcpSocket | undefined): void {
  if (!ports.has(transport) && socket?.localPort !== undefined) {
    ports.set(transport, socket.localPort);
  }
}

// `prepare` makes each dial's transport; the dial then connects it at once.
const handler = ProtocolHandler.prototype as unknown as Prepared;
const prepare = handler.prepare;
handler.prepare = function portedPrepare(this: Prepared) {
  const prepared = prepare.call(this);
  const transport = this.transport as Transport;
  const tcpDial = transport.dial;
  if (typeof tcpDial === "function") {
    transport.dial = async function portedDial(this: Transport, ...args: unknown[]) {
      const socket = await tcpDial.apply(this, args);
      noteSocket(this, socket);
      return socket;
    };
  }
  // A dial that times out closes its transport before its connect callback may have run, so the
  // socket still pending then names the port.
  const close = transport.close;
  if (typeof close === "function") {
    transport.close = function portedClose(this: Transport, ...args: unknown[]) {
      noteSocket(this, this.socket ?? this.pending);
      return close.apply(this, args);
    };
  }
  armed.set(transport, performance.now());
  return prepared;
};

const dial = ProtocolHandler.prototype.dial;

ProtocolHandler.prototype.dial = async function timedDial(this: ProtocolHandler, server) {
  const called = performance.now();
  const report = (outcome: "connected" | "failed") => {
    const started = armed.get(this.transport) ?? called;
    console.error(
      `envoy-dial-timer: ${outcome} ${Math.round(performance.now() - started)} ms port ${ports.get(this.transport) ?? "-"}`
    );
  };
  try {
    await dial.call(this, server);
  } catch (error) {
    report("failed");
    throw error;
  }
  report("connected");
};
