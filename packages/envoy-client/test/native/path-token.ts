import { newDpopKey } from "@legion/cipher-client/dpop";
import { loopbackHost } from "@legion/test-fixtures/loopback-host";
import type { PathServers } from "../../src/envoy-settings";
import type { NativePathCapabilities } from "../../src/host/transport-path";
import type { NatsToken } from "../../src/nats-credential";
import { rightsTo, SESSION } from "./hub-bench";

const key = await newDpopKey();

export const NATIVE_CAPABLE: NativePathCapabilities = {
  durableRecords: true,
  confirmsDurableWrites: true,
  removalRequestsAndReports: true,
  library: { roleMail: true, sessionMailR7ToR11: true },
  listenerSocket: false,
  takesBackQueued: true,
};

export const PATH_SERVERS = {
  relay: { urls: ["nats://relay.example.com:4222"], setting: "ENVOY_NATS_URL" },
  native: { urls: ["nats://native.example.com:4222"], setting: "ENVOY_NATIVE_NATS_URL" },
} satisfies PathServers;

const TLS_HANDSHAKE = 0x16;

export function wssServers() {
  const servers = [1, 2].map(() => {
    let dials = 0;
    const listener = Bun.listen({
      hostname: loopbackHost(),
      port: 0,
      socket: {
        data(socket, bytes) {
          if (bytes[0] === TLS_HANDSHAKE) dials += 1;
          socket.end();
        },
      },
    });
    return {
      url: `wss://${listener.hostname}:${listener.port}`,
      isDialled: () => dials > 0,
      stop: () => listener.stop(true),
    };
  });
  return {
    setting: servers.map(({ url }) => url).join(","),
    areDialled: () => servers.every(({ isDialled }) => isDialled()),
    stop: () => {
      for (const { stop } of servers) stop();
    },
  };
}

export function pathToken(
  accessToken: string,
  path: string,
  pathProblem = "",
  pathPlace: number | null = null
): NatsToken {
  return {
    key,
    session: SESSION,
    renewsAt: Date.now() + 3_600_000,
    token: {
      accessToken,
      tokenType: "DPoP",
      expiresAt: new Date(Date.now() + 7_200_000),
      credentialId: "credential",
      credentialExpiresAt: null,
      scope: "",
      approveRequest: null,
      path,
      pathPlace,
      pathProblem,
      listDiffers: "",
      sends: "",
      authority: rightsTo("ACME"),
    },
  };
}
