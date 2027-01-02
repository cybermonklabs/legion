import { readFileSync } from "node:fs";
import { basename } from "node:path";
import { plugin } from "bun";

const NATIVE_MODULE = /[\\/]envoy-client[\\/]src[\\/]native[\\/].+\.ts$/;

export function watchNativeModules(
  loading: (module: string) => void = () => undefined
): ReadonlySet<string> {
  const loaded = new Set<string>();
  plugin({
    name: "native-module-watch",
    setup(build) {
      build.onLoad({ filter: NATIVE_MODULE }, ({ path }) => {
        loaded.add(basename(path));
        loading(basename(path));
        return { contents: readFileSync(path, "utf8"), loader: "ts" };
      });
    },
  });
  return loaded;
}

export function dialledServers(hostname: string) {
  const first = Promise.withResolvers<"native" | "relay">();
  const listen = (path: "native" | "relay"): string => {
    const server = Bun.listen({
      hostname,
      port: 0,
      socket: {
        open(socket) {
          first.resolve(path);
          socket.end();
        },
        data: () => undefined,
      },
    });
    return `nats://${server.hostname}:${server.port}`;
  };
  return { native: listen("native"), relay: listen("relay"), first: first.promise };
}

export const pathGrant = (token: string, answer: object) => ({
  access_token: token,
  issued_token_type: "urn:ietf:params:oauth:token-type:access_token",
  token_type: "DPoP",
  expires_in: 900,
  authority: {
    scope: "named",
    read_only: false,
    approve_only: false,
    projects: ["ACME"],
    binding_generation: 0,
    on_behalf_of: "service:example",
  },
  ...answer,
});
