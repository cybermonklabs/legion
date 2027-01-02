import { brokerRouteConfigured } from "../broker-credential";
import {
  type ActiveDispatchConfig,
  type DispatchEnvironment,
  dispatchSettings,
  tokenFilesSet,
} from "../dispatch-config";
import type { DispatchHost } from "../dispatch-cwd";
import { registeredCodexSession, sessionDirectory } from "../dispatch-session-directory";
import { formatDispatchWarning } from "../dispatch-warning";
import type { EnvoyConfig, SectionOff } from "../envoy-config";
import { messageFor } from "../errors";
import {
  handedConfigFile,
  type SessionConfigFile,
  sessionConfigFile,
  sessionDispatchSettings,
} from "../session-settings";

export const HOSTS = ["omp", "claude", "codex"] as const satisfies readonly DispatchHost[];

const NO_DISPATCH =
  "no Dispatch is set; set DISPATCH_URL, and a credential (DISPATCH_TOKEN, DISPATCH_TOKEN_FILE, DISPATCH_BROKER_TOKEN_FILE and DISPATCH_BROKER_DPOP_KEY_FILE, or the broker's AGENT_SECRETS_URL and AGENT_SECRETS_MACHINE_IDENTITY)";

const NO_FILE: EnvoyConfig = {
  kind: "read",
  path: "",
  dispatch: {},
  envoy: {},
  checkout: null,
  missing: null,
  warnings: [],
};

export type HostSession =
  | {
      readonly host: DispatchHost;
      readonly localSessionId: string;
      readonly file: SessionConfigFile;
    }
  | { readonly problem: string };

function hostSession(
  hostName: string | undefined,
  env: Readonly<Record<string, string>>,
  fallbackSession?: string
): HostSession {
  const host = HOSTS.find((name) => name === hostName);
  if (host === undefined) {
    return {
      problem:
        hostName === undefined
          ? "dispatch: DISPATCH_HOST is not set. The host plugin sets it in an agent's shell. From an agent's session, send the command as a bash call. To run dispatch by hand, set DISPATCH_HOST, and set DISPATCH_SESSION_ID to the id of your own session."
          : `dispatch: DISPATCH_HOST is ${JSON.stringify(hostName)}, not omp, claude or codex.`,
    };
  }
  const [localSession, sessionVariable] =
    host === "claude"
      ? [
          env["ENVOY_SESSION_ID"] ?? env["CLAUDE_CODE_SESSION_ID"],
          "ENVOY_SESSION_ID or CLAUDE_CODE_SESSION_ID",
        ]
      : host === "codex"
        ? [registeredCodexSession(env) ?? env["CODEX_THREAD_ID"], "CODEX_THREAD_ID"]
        : [env["DISPATCH_SESSION_ID"], "DISPATCH_SESSION_ID"];
  const localSessionId = localSession ?? fallbackSession;
  if (localSessionId === undefined) {
    return {
      problem: `dispatch: ${sessionVariable} is not set, so this call has no session to act as. The host plugin sets it in an agent's shell.`,
    };
  }
  const file =
    (env["DISPATCH_HOST"] === undefined ? null : handedConfigFile(env)) ??
    sessionConfigFile(host, env);
  return { host, localSessionId, file };
}

export type HostSessionDirectory =
  | (Exclude<HostSession, { readonly problem: string }> & { readonly dir: string })
  | { readonly problem: string };

export function hostSessionDirectory(
  hostName: string | undefined,
  env: Readonly<Record<string, string>>,
  fallbackSession?: string
): HostSessionDirectory {
  const hosted = hostSession(hostName, env, fallbackSession);
  if ("problem" in hosted) return hosted;
  try {
    return { ...hosted, dir: sessionDirectory(env, hosted.localSessionId) };
  } catch (error) {
    return { problem: messageFor(error) };
  }
}

export type HostedDispatch = { readonly warnings: readonly string[] } & (
  | { readonly config: ActiveDispatchConfig }
  | { readonly problem: string }
);

export async function hostedDispatch(
  file: SessionConfigFile,
  env: DispatchEnvironment,
  options: { readonly cwd: string; readonly session: string }
): Promise<HostedDispatch> {
  if (file.path === null) return { problem: `dispatch: ${file.error}`, warnings: [] };
  const { dispatch: resolution, warnings } = await sessionDispatchSettings(file, env, {
    ...options,
    tokenFiles: true,
  });
  const lines = warnings.map(formatDispatchWarning);
  if (!resolution.enabled) {
    return {
      problem:
        resolution.error === null
          ? `dispatch: ${resolution.notice}`
          : `dispatch: dispatch config: ${resolution.error}`,
      warnings: lines,
    };
  }
  return { config: resolution, warnings: lines };
}

function namesNoCredential(env: DispatchEnvironment): boolean {
  if (env.DISPATCH_TOKEN !== undefined || env.DISPATCH_TOKEN_FILE !== undefined) return false;
  try {
    return !brokerRouteConfigured(env).traded;
  } catch {
    return false;
  }
}

export function dispatchWithoutFile(env: DispatchEnvironment, session: string | undefined) {
  return dispatchSettings(env, NO_FILE, { session, tokenFiles: true });
}

export async function unhostedDispatch(
  env: DispatchEnvironment,
  command: string,
  session = env["DISPATCH_SESSION_ID"]
): Promise<{ readonly config: ActiveDispatchConfig } | { readonly problem: string }> {
  const resolution = await dispatchWithoutFile(env, session);
  if (resolution.enabled) return { config: resolution };
  return {
    problem:
      tokenFilesSet(env) === undefined && (env.DISPATCH_URL === undefined || namesNoCredential(env))
        ? `dispatch ${command} was not called: ${NO_DISPATCH}`
        : `dispatch ${command} was not called: dispatch config: ${resolution.error ?? resolution.notice}`,
  };
}

export function programWithoutPlugin(program: string | undefined): boolean {
  return !HOSTS.some((host) => program === host);
}

export type CallSession =
  | (Exclude<HostSessionDirectory, { readonly problem: string }> & {
      readonly dispatchSessionId: string;
    })
  | {
      readonly host: undefined;
      readonly dispatchSessionId: string | undefined;
      readonly localSessionId: string | undefined;
      readonly file: undefined;
      readonly dir: undefined;
    };

export function callSession(
  hostless: boolean,
  hostName: string | undefined,
  env: Readonly<Record<string, string>>,
  managedSession?: string
): CallSession | { readonly problem: string } {
  if (hostless) {
    const localSessionId = managedSession ?? env["DISPATCH_SESSION_ID"];
    return {
      host: undefined,
      localSessionId,
      dispatchSessionId: localSessionId,
      file: undefined,
      dir: undefined,
    };
  }
  const local = hostSessionDirectory(hostName, env, managedSession);
  if ("problem" in local) return local;
  return { ...local, dispatchSessionId: managedSession ?? local.localSessionId };
}

export async function callDispatch(
  session: CallSession,
  env: DispatchEnvironment,
  options: { readonly cwd: string; readonly command: string }
): Promise<HostedDispatch> {
  return session.file === undefined
    ? { warnings: [], ...(await unhostedDispatch(env, options.command, session.dispatchSessionId)) }
    : await hostedDispatch(session.file, env, {
        cwd: options.cwd,
        session: session.dispatchSessionId,
      });
}

function dispatchOffText(off: SectionOff): string {
  return off.error === null ? off.notice : `dispatch config: ${off.error}`;
}

export async function dryRunDispatch(
  session: CallSession,
  env: DispatchEnvironment,
  options: { readonly cwd: string; readonly command: string }
): Promise<
  { readonly warnings: readonly string[] } & (
    | { readonly config: ActiveDispatchConfig }
    | { readonly off: string }
  )
> {
  if (session.file === undefined) {
    const resolved = await unhostedDispatch(env, options.command, session.dispatchSessionId);
    return "problem" in resolved
      ? { warnings: [], off: resolved.problem }
      : { warnings: [], config: resolved.config };
  }
  const { file } = session;
  const resolved = await sessionDispatchSettings(file, env, {
    cwd: options.cwd,
    session: session.dispatchSessionId,
    tokenFiles: true,
  });
  const settings = resolved.dispatch;
  const warnings = resolved.warnings.map(formatDispatchWarning);
  return settings.enabled
    ? { warnings, config: settings }
    : { warnings, off: file.path === null ? file.error : dispatchOffText(settings) };
}
