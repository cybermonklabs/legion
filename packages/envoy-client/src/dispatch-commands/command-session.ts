import { goTrimSpace } from "@legion/contracts/go-blank";
import { isLauncherManaged, launcherIdentity } from "../dispatch-launcher-cli";
import { messageFor } from "../errors";
import { type CallSession, callSession, programWithoutPlugin } from "./host-session";

export async function managedDispatchSession(
  rawEnv: Readonly<Record<string, string | undefined>>
): Promise<{ session: string | undefined } | { problem: string }> {
  if (!isLauncherManaged(rawEnv)) return { session: undefined };
  try {
    const identity = await launcherIdentity(rawEnv);
    if (identity === undefined || goTrimSpace(identity.session) === "") {
      return { problem: "dispatch: launcher socket set but identity unavailable" };
    }
    return { session: identity.session };
  } catch (error) {
    return { problem: `dispatch: launcher identity failed: ${messageFor(error)}` };
  }
}

/** The session of a command that runs on. Where the program that started it has no plugin, and no launcher
 *  names the session, `withoutPlugin` says whether DISPATCH_SESSION_ID alone may name it. */
export async function commandSession(
  rawEnv: Readonly<Record<string, string | undefined>>,
  env: Readonly<Record<string, string>>,
  program: string | undefined,
  withoutPlugin: "take" | "refuse"
): Promise<CallSession | { readonly problem: string }> {
  const managed = await managedDispatchSession(rawEnv);
  if ("problem" in managed) return managed;
  const hostless =
    programWithoutPlugin(program) && (withoutPlugin === "take" || managed.session !== undefined);
  return callSession(hostless, program, env, managed.session);
}
