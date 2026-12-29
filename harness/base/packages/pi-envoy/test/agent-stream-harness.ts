import { expect } from "bun:test";
import { AGENT_STREAM_PROTOCOL, agentStreamFramesSubject } from "@legion/contracts";
import { until } from "@legion/test-fixtures/wait";
import { z } from "zod";
import { rowProbe } from "./extension-harness";
import { natsState } from "./listener-stand-in";

const replaySchema = z.object({
  conversation: z.object({ id: z.string(), seq: z.number() }).optional(),
  earlier: z.string().nullable().optional(),
  frames: z.array(z.record(z.string(), z.unknown())),
});

const read = (data: Uint8Array | undefined): unknown => JSON.parse(new TextDecoder().decode(data));

export const replayAnswer = async (session: string, inbox: string) => {
  const control = natsState.controls.get(`agentstream.${session}.control`);
  expect(control?.active()).toBe(true);
  const before = natsState.published.length;
  const answers = () => natsState.published.filter((each) => each.subject === inbox);
  const ask = async () => {
    const asked = answers().length;
    control?.push(JSON.stringify({ type: "replay", v: AGENT_STREAM_PROTOCOL }), inbox);
    await until(
      `the replay answer on ${inbox}`,
      rowProbe(() => answers().length > asked)
    );
    return replaySchema.parse(read(answers().at(-1)?.data));
  };
  control?.push(JSON.stringify({ type: "watch", v: AGENT_STREAM_PROTOCOL }));
  const first = await ask();
  if (first.conversation !== undefined || first.frames.length > 0) return first;
  // The publisher orders a long history in slices of real time and answers with nothing between two
  // of them. Its notice then tells a viewer to ask again.
  await until(
    `the notice to ask for ${session}'s replay again`,
    rowProbe(() =>
      natsState.published
        .slice(before)
        .some(
          ({ data, subject }) =>
            subject === agentStreamFramesSubject(session) &&
            z.object({ kind: z.string() }).parse(read(data)).kind === "replay-needed"
        )
    )
  );
  return ask();
};
