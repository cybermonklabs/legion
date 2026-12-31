import { type EnvoyPresence, isNativeSessionId } from "@legion/contracts/envoy-native";
import type { SessionMailHost, SessionMailOptions } from "./host";
import type { SignedIn } from "./mail-connection";
import { MailLinks, type MailLinksOptions } from "./mail-links";
import type { NativeMailOptions, SessionMail } from "./mail-options";
import { NativeMail } from "./native-mail";

export { type BrokerSignInOptions, brokerSignIn } from "./broker-sign-in";
export type { NativeClock } from "./clock";
export type * from "./host";
export type { TakeOrder } from "./mail-agent-stream";
export type { SignedIn } from "./mail-connection";
export type { Ended, RoleHolder, SessionMail } from "./mail-options";

/** Everything that a program names to open one session. */
export interface SessionMailOpening {
  readonly session: string;
  /** This run of the program: the `client_instance_id` of its presence. */
  readonly process: string;
  /** What `brokerSignIn` returns, passed on unread: its fields are the library's own. */
  readonly signIn: (signal: AbortSignal) => Promise<SignedIn>;
  /** Asked again before each presence that goes out. */
  readonly presence: () => EnvoyPresence;
  readonly log: (level: "info" | "warn" | "error", text: string) => void;
  readonly host: SessionMailHost;
  /** What the host gives back at a start. */
  readonly start: SessionMailOptions;
  readonly clock?: NativeMailOptions["clock"];
  readonly random?: NativeMailOptions["random"];
}

type Opening = Pick<MailLinksOptions, "signIn" | "presence"> &
  Pick<NativeMailOptions, "session" | "process" | "log" | "clock" | "random">;

/** Opens role mail alone. For one session a program opens this or `openSessionMail`, and not both. */
export function openRoleMail(
  options: Opening & Pick<Extract<NativeMailOptions, { sessionMail?: undefined }>, "host">
): NativeMail {
  const links = linksOf(options);
  const mail = new NativeMail({ ...options, wire: links, capabilities: links.capabilities });
  links.start(mail);
  return mail;
}

/** Opens a session's roles and its mail together. It throws where no native session can have the id. */
export function openSessionMail({ start, ...options }: SessionMailOpening): SessionMail {
  const links = linksOf(options);
  const mail = new NativeMail({
    ...options,
    sessionMail: start,
    wire: links,
    capabilities: links.capabilities,
  });
  links.start(mail);
  return {
    ready: mail.ready,
    change: (changes) => mail.change(changes),
    status: () => mail.status(),
    close: (withinMs) => mail.close(withinMs),
    end: (withinMs) => mail.end(withinMs),
    sendFrame: links.sendFrame,
    onOrder: links.onOrder,
    want: (role, previous) => mail.want(role, previous),
    take: (role, seen) => mail.take(role, seen),
    release: (role, mode) => mail.release(role, mode),
    holder: (role) => mail.holder(role),
  };
}

function linksOf(options: Opening): MailLinks {
  if (!isNativeSessionId(options.session))
    throw new Error(`no native session can have the id ${JSON.stringify(options.session)}`);
  return new MailLinks(options);
}
