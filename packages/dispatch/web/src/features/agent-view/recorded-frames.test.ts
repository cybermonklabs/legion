import { expect, test } from "bun:test";

import claudeCode from "./__fixtures__/live-frames-claude-code-at-41c4cb20.json";
import codex from "./__fixtures__/live-frames-codex-at-41c4cb20.json";
import ohMyPi from "./__fixtures__/live-frames-oh-my-pi-at-41c4cb20.json";
import { applyFrames, EMPTY_CONVERSATION, toThreadMessages } from "./conversation";
import { readRenderableFrame } from "./renderable-frame";

interface Recording {
  readonly runtime: string;
  readonly replays: readonly { readonly frames: readonly unknown[] }[];
  readonly live: readonly unknown[];
}

const recordings: readonly { readonly calls: readonly string[]; readonly fixture: Recording }[] = [
  { calls: ["task", "todo"], fixture: ohMyPi },
  { calls: ["Agent", "TaskCreate", "TaskUpdate"], fixture: claudeCode },
  { calls: ["spawn_agent", "wait_agent"], fixture: codex },
];

const HOOK_FRAMES: readonly unknown[] = ["conversation", "replay-needed"];

for (const { calls, fixture } of recordings) {
  test(`every frame ${fixture.runtime}'s publisher sent before tool kinds is read and drawn`, () => {
    const frames = [...fixture.replays.flatMap((replay) => replay.frames), ...fixture.live].filter(
      (frame) =>
        typeof frame !== "object" ||
        frame === null ||
        !HOOK_FRAMES.includes(Reflect.get(frame, "kind"))
    );
    expect(frames.length).toBeGreaterThan(0);
    for (const frame of frames) expect(readRenderableFrame(frame)).toBeDefined();

    const conversation = applyFrames(EMPTY_CONVERSATION, frames);
    const named = new Set(
      conversation.messages.flatMap((message) =>
        message.parts.flatMap((part) => (part.type === "tool-call" ? [part.toolName] : []))
      )
    );
    for (const call of calls) expect(named).toContain(call);
    expect(toThreadMessages(conversation)).toHaveLength(conversation.messages.length);
  });
}
