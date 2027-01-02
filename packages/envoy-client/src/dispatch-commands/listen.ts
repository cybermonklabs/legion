import { LOOPBACK_HOST } from "@legion/cipher-client/loopback";
import { normalizeSubscriptionTopic } from "@legion/contracts";
import type { RequestCredential } from "../bearer";
import type { DispatchCliIo } from "../dispatch-cli";
import { LISTEN_COMMAND, listenHelp, parseListenArgv } from "../dispatch-listen-command";
import { sessionDirectory } from "../dispatch-session-directory";
import { commandSession } from "./command-session";
import { OK, USAGE } from "./exit-codes";
import { callDispatch } from "./host-session";

const SESSION_ID_FROM_OUTSIDE = /^[A-Za-z0-9_-]{1,128}$/;

export interface ListenCommandIo extends Omit<DispatchCliIo, "userAgent"> {
  readonly userAgent: string;
  readonly hostName: () => string | undefined;
  /** Ends once the text has left this process, and fails where it cannot. */
  readonly write: (text: string) => Promise<void>;
  readonly dispatchFetch: (credential: RequestCredential) => typeof fetch;
}

export async function listenCommand(
  rest: readonly string[],
  env: Record<string, string>,
  rawEnv: Readonly<Record<string, string | undefined>>,
  io: ListenCommandIo
): Promise<number> {
  const say = (text: string): void => io.stderr(`dispatch listen: ${text}\n`);
  const refuse = (text: string): number => {
    say(text);
    return USAGE;
  };
  const parsed = parseListenArgv(rest);
  if (parsed.kind === "help") {
    io.stdout(listenHelp());
    return OK;
  }
  if (parsed.kind === "refused") return refuse(`${parsed.problem} Run dispatch listen --help.`);
  const hosted = await commandSession(rawEnv, env, io.hostName(), "take");
  if ("problem" in hosted) return refuse(hosted.problem);
  const session = hosted.dispatchSessionId;
  if (session === undefined)
    return refuse(
      "This shell names no session. Set DISPATCH_SESSION_ID to an id that is this agent's own, such as the id of its conversation."
    );
  if (!SESSION_ID_FROM_OUTSIDE.test(session))
    return refuse(
      `The session id ${JSON.stringify(session)} does not fit. Envoy takes 1 to 128 letters, digits, "_" and "-".`
    );
  const directory = sessionDirectory(env, session);
  if (parsed.kind === "next") {
    const { listenNext } = await import("../listen-next");
    return await listenNext({
      directory,
      write: io.write,
      say,
      now: io.now ?? Date.now,
      sleep: io.sleep ?? Bun.sleep,
    });
  }
  const resolved = await callDispatch(hosted, env, { cwd: io.cwd, command: LISTEN_COMMAND });
  for (const line of resolved.warnings) say(line);
  if ("problem" in resolved) return refuse(resolved.problem);
  const { config } = resolved;
  if (config.credential.scheme !== "Bearer")
    return refuse(
      "This session signs in to Dispatch at the secrets broker, and its plugin receives its messages. This command is for a session with an agent token (DISPATCH_TOKEN or DISPATCH_TOKEN_FILE)."
    );
  const address = new URL(config.url);
  if (address.protocol !== "https:" && !LOOPBACK_HOST.test(address.hostname))
    return refuse(
      `The address of Dispatch, ${address.origin}, is not encrypted. DISPATCH_URL must begin with https://, or name this machine itself.`
    );
  const { listen } = await import("../dispatch-listen");
  return await listen({
    server: parsed.server,
    follow: parsed.follow.map(normalizeSubscriptionTopic),
    session,
    directory,
    config,
    cwd: io.cwd,
    version: io.userAgent.split(/[/ ]/)[1] ?? "",
    userAgent: io.userAgent,
    fetchImpl: io.dispatchFetch(config.credential),
    say,
  });
}
