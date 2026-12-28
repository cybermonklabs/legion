import type {
  DeclareWaitAnswer,
  LauncherAgentIdentity,
  LauncherSocket,
  StartTaskAnswer,
} from "./launcher-client";
import {
  LAUNCHER_SOCKET_VARIABLE,
  requestAgent,
  requestDeclareWait,
  requestStartTask,
} from "./launcher-client";

export type { DeclareWaitAnswer, LauncherAgentIdentity, StartTaskAnswer };
export { LAUNCHER_SOCKET_VARIABLE };

export function launcherSocketPath(
  env: Readonly<Record<string, string | undefined>>
): string | undefined {
  const value = env[LAUNCHER_SOCKET_VARIABLE];
  if (value === undefined || value === "") return undefined;
  return value;
}

export function isLauncherManaged(env: Readonly<Record<string, string | undefined>>): boolean {
  return launcherSocketPath(env) !== undefined;
}

export async function queryAgentIdentity(socket: LauncherSocket): Promise<LauncherAgentIdentity> {
  return requestAgent(socket);
}

export async function queryStartTask(socket: LauncherSocket): Promise<StartTaskAnswer> {
  return requestStartTask(socket);
}

export async function declareWait(socket: LauncherSocket, key: string): Promise<DeclareWaitAnswer> {
  return requestDeclareWait(socket, key);
}
