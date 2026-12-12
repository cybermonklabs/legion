import type { AgentsLiveBody, AgentsLiveView, LiveClientFrame } from "@legion/contracts";

import {
  atLeastOne,
  byDeadline,
  LIST_COUNTERS,
  type ListFrames,
  type ListScope,
  listMetrics,
} from "./list-views";

/** The same applied agents body the page received, optionally narrowed to one scope. */
export function rosterBody(frames: ListFrames, scope?: ListScope): AgentsLiveBody {
  const body = frames.body("agents", scope);
  if (body === undefined || !("agents" in body)) throw new Error("UNKNOWN: no agents view body");
  return body;
}

export type AgentsSubscribe = Extract<LiveClientFrame, { type: "subscribe" }> & {
  readonly view: AgentsLiveView;
};

/** Every agents subscribe since the frame position, including those later released. */
export function rosterSubscribes(frames: ListFrames, after = 0): AgentsSubscribe[] {
  return frames.sockets.sent
    .slice(after)
    .filter(
      (frame): frame is AgentsSubscribe =>
        frame.type === "subscribe" && frame.view.kind === "agents"
    );
}

/** The active agents views since `after`. Mark the sent-frame position before a full document
 *  navigation: closing that document's socket need not send individual unsubscribes. */
export function activeRosterViews(frames: ListFrames, after = 0): AgentsSubscribe[] {
  const active = new Map<string, AgentsSubscribe>();
  for (const frame of frames.sockets.sent.slice(after)) {
    if (frame.type === "subscribe" && frame.view.kind === "agents")
      active.set(frame.sub, frame as AgentsSubscribe);
    if (frame.type === "unsubscribe") active.delete(frame.sub);
  }
  return [...active.values()];
}

/** A positive source barrier for an unchanged view: the real server, not page.clock, has read
 *  the fake listener again. The row observes the no-frame window after this read. */
export async function rosterReads(): Promise<number> {
  return atLeastOne(
    (await listMetrics()).counted(LIST_COUNTERS.reads, {
      kind: "agents",
      source: "listener",
    }),
    "agents listener reads"
  );
}

export async function nextRosterRead(before: number, changed: number): Promise<number> {
  return byDeadline(
    "the roster refresher reads the listener after the change",
    changed,
    10_000,
    rosterReads,
    (count) => count > before
  );
}
