import { pathTokens } from "../broker-credential";
import { type EnvoyInbound, type PathServers, pathServers } from "../envoy-settings";
import type { BrokerSignInOptions } from "../native/broker-sign-in";
import type { SessionMailOpening } from "./session-mail";
import type { NativePath } from "./session-transport";

export interface NativeBuild extends NativePath {
  readonly removalRequestsAndReports: boolean;
}

type SignIn = SessionMailOpening["signIn"];

export const releasedNative: NativeBuild = {
  removalRequestsAndReports: true,
  broker: (request, session) => pathTokens(process.env, session, request),
  async openSessionMail(options) {
    const { openSessionMail } = await import("../native/mail-open");
    return openSessionMail(options);
  },
};

export function nativeWayServers(inbound: EnvoyInbound | undefined): PathServers | undefined {
  const servers = pathServers(inbound);
  return servers?.native === undefined ? undefined : servers;
}

export function signInOnDemand(options: BrokerSignInOptions): SignIn {
  let made: Promise<SignIn> | undefined;
  return async (signal, need) => {
    made ??= import("../native/broker-sign-in").then(({ brokerSignIn }) => brokerSignIn(options));
    const signIn = await made;
    return await signIn(signal, need);
  };
}
