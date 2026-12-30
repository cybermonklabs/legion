import { randomFrom } from "../random";
import type { Draw, RunWorld } from "./data";

/** Where second 0 of a script lies on the virtual clock. */
export const BEGIN_MS = 1_800_000_000_000;
export const HOUR_MS = 3_600_000;
export const DAY_MS = 24 * HOUR_MS;

const ALMOST_ONE = 1 - 2 ** -32;

/** The times that the file gives as fields of `world` or leaves to its player. */
export interface Times {
  readonly serveAfter: number;
  readonly heartbeatEvery: number;
  readonly firstNumber: number;
  readonly firstLog: number;
}

export function timesOf(world: RunWorld): Times {
  return {
    serveAfter: ms(world.serve_after ?? 0.05),
    heartbeatEvery: 90_000,
    firstNumber: world.first_number ?? 40,
    firstLog: world.first_log ?? 90_100,
  };
}

export function ms(seconds: number): number {
  return Math.round(seconds * 1_000);
}

/** The last one of `all` for which `isIt` holds. */
export function latest<T>(all: readonly T[], isIt: (one: T) => boolean): T | undefined {
  return all.filter(isIt).at(-1);
}

export function drawFrom(draw: Draw): () => number {
  if (draw === "shortest") return () => 0;
  if (draw === "longest") return () => ALMOST_ONE;
  return randomFrom(draw);
}
