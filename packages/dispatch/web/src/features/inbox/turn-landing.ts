import { createContext } from "react";

const LANDING = "threadsLandTurn";

export const TurnLanding = createContext<string | undefined>(undefined);

export function turnLanding(turn: string): Readonly<Record<string, string>> {
  return { [LANDING]: turn };
}

export function landingTurnOf(state: unknown): string | undefined {
  if (typeof state !== "object" || state === null) return undefined;
  const turn = (state as Record<string, unknown>)[LANDING];
  return typeof turn === "string" ? turn : undefined;
}
