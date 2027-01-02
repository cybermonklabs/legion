import { type EnvoyPresence, isNativeSessionId } from "@legion/contracts/envoy-native";
import type { SessionMailHost, SessionMailOptions } from "./host";
import type { SignIn } from "./mail-connection";
import { MailLinks, type MailLinksOptions } from "./mail-links";
import type { NativeMailOptions, SessionMail } from "./mail-options";
import { NativeMail } from "./native-mail";

export { type BrokerSignInOptions, brokerSignIn } from "./broker-sign-in";
export type { NativeClock } from "./clock";
export type * from "./host";
export type { TakeOrder } from "./mail-agent-stream";
export type { PathNeed, SignedIn, SignIn } from "./mail-connection";
export type { Ended, RoleHolder, SessionMail } from "./mail-options";
export type {
  GivenUpSend,
  SendAnswer,
  SendEnd,
  SendRequest,
  SendTarget,
  SessionSends,
} from "./own-sends";

export interface SessionMailOpening {
  readonly session: string;
  readonly process: string;
  readonly signIn: SignIn;
  readonly presence: () => EnvoyPresence;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly sendLog?: SessionMailOpening["log"];
  readonly host: SessionMailHost;
  readonly start: SessionMailOptions;
  readonly clock?: NativeMailOptions["clock"];
  readonly random?: NativeMailOptions["random"];
}

export type RoleMail = Pick<SessionMail, "want" | "take" | "release" | "holder" | "close">;

type Opening = Pick<MailLinksOptions, "signIn" | "need" | "presence"> &
  Pick<NativeMailOptions, "session" | "process" | "log" | "clock" | "random">;

export function openRoleMail(
  options: Opening & Pick<Extract<NativeMailOptions, { sessionMail?: undefined }>, "host">
): RoleMail {
  const links = linksOf(options);
  const mail = new NativeMail({ ...options, wire: links, capabilities: links.capabilities });
  links.start(mail);
  return { ...rolesOf(mail), close: (withinMs) => mail.close(withinMs) };
}

export function openSessionMail({ start, ...options }: SessionMailOpening): SessionMail {
  const links = linksOf({ ...options, need: "session-mail" });
  const mail = new NativeMail({
    ...options,
    sessionMail: start,
    wire: links,
    capabilities: links.capabilities,
  });
  links.start(mail);
  return {
    ready: mail.ready,
    sends: links.sends,
    change: (changes) => mail.change(changes),
    status: () => mail.status(),
    close: (withinMs) => mail.close(withinMs),
    end: (withinMs, why) => mail.end(withinMs, why),
    sendFrame: links.sendFrame,
    onOrder: links.onOrder,
    ...rolesOf(mail),
  };
}

const rolesOf = (mail: NativeMail): Omit<RoleMail, "close"> => ({
  want: (role, previous) => mail.want(role, previous),
  take: (role, seen) => mail.take(role, seen),
  release: (role, mode) => mail.release(role, mode),
  holder: (role) => mail.holder(role),
});

function linksOf(options: Opening): MailLinks {
  if (!isNativeSessionId(options.session))
    throw new Error(`no native session can have the id ${JSON.stringify(options.session)}`);
  return new MailLinks(options);
}
