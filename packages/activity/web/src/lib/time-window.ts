import { createContext, useContext } from "react";
import type { TimeWindow } from "../../../shared/types";

export const defaultHours = 24;

export function recentWindow(hours: number): TimeWindow {
  const to = Date.now();
  return { from: new Date(to - hours * 3_600_000).toISOString(), to: new Date(to).toISOString() };
}

export const TimeWindowContext = createContext<TimeWindow | null>(null);

export function useTimeWindow(): TimeWindow {
  const window = useContext(TimeWindowContext);
  if (!window) throw new Error("No time window was supplied.");
  return window;
}
