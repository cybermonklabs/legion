import { envoyPluginInterface, readEnvoyPluginInterface } from "./interface";

export const CONTROLLER_START_TAG = "legion:controller-start";

export function markStartupTurnPending(sessionID: string): void {
  envoyPluginInterface().startupTurn = { session: sessionID, sentAt: undefined };
}

export function markStartupTurnSent(sessionID: string): void {
  envoyPluginInterface().startupTurn = { session: sessionID, sentAt: Date.now() };
}

export function clearStartupTurn(sessionID: string): void {
  const reading = readEnvoyPluginInterface();
  if (reading.kind !== "present") return;
  if (reading.iface.startupTurn?.session !== sessionID) return;
  reading.iface.startupTurn = undefined;
}
