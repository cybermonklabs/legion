import { dirname, join } from "node:path";
import type { ConnectionOptions, NatsConnection } from "@nats-io/nats-core";
import {
  NatsConnectionImpl,
  setTransportFactory,
  type Transport,
} from "@nats-io/nats-core/internal";

/** transport-node's own transport and resolver, the ones its `connect` sets: its package exports
 *  neither, and its exports map refuses a static import of the file that holds them, so they are
 *  read from that file by its path, the module its `connect` imports. The resolver is exported
 *  for the rows that resolve as nats.js does. */
const { NodeTransport, nodeResolveHost } = (await import(
  join(dirname(Bun.resolveSync("@nats-io/transport-node", import.meta.dir)), "node_transport.js")
)) as {
  readonly NodeTransport: new () => Transport;
  readonly nodeResolveHost: (host: string) => Promise<string[]>;
};

export { nodeResolveHost };

/**
 * nats.js's `connect`, with the name of each server resolved by `lookup` in place of the system
 * resolver: nats.js's own `connect` sets its transport (and so its resolver) at every call, so a
 * row that needs a name with two addresses, or a slow lookup, opens its connection through the
 * transport factory itself, as that `connect` does. `onTransport` is told of each transport a
 * dial makes (the handshake rows mark their timer record there).
 */
export function connectResolving(
  lookup: (host: string) => Promise<string[]>,
  onTransport: () => void = () => {}
) {
  return (opts: ConnectionOptions): Promise<NatsConnection> => {
    setTransportFactory({
      factory: () => {
        onTransport();
        return new NodeTransport();
      },
      dnsResolveFn: lookup,
    });
    return NatsConnectionImpl.connect(opts);
  };
}
