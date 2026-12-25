import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

const fixtures = fileURLToPath(new URL("../../../contracts/fixtures/live/", import.meta.url));

const loaded = new Map<string, Record<string, unknown>>();

function frame(name: string): Record<string, unknown> {
  let held = loaded.get(name);
  if (held === undefined) {
    held = JSON.parse(readFileSync(`${fixtures}${name}.json`, "utf8")) as Record<string, unknown>;
    loaded.set(name, held);
  }
  return held;
}

const openingFrames: Record<string, string> = {
  agent: "agent",
  events: "events_start",
  timeline: "snapshot",
};

export interface LiveClientFrame {
  type?: string;
  sub?: string;
  view?: { kind?: string };
}

export function answerTo(sent: LiveClientFrame): Record<string, unknown> | undefined {
  if (sent.type === "heartbeat") return frame("heartbeat");
  if (sent.type !== "subscribe") return undefined;
  const opening = openingFrames[sent.view?.kind ?? ""];
  if (opening === undefined) return undefined;
  return { ...frame(opening), sub: sent.sub };
}
