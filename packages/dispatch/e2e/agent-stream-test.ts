import { answerAgentStream } from "./stack-bus";
import { test } from "./test";

export type AnswerAgentStream = (
  ...args: Parameters<typeof answerAgentStream>
) => Promise<void>;

export const agentStreamTest = test.extend<{ answerAgent: AnswerAgentStream }>({
  // biome-ignore lint/correctness/noEmptyPattern: the answers take no other fixture.
  answerAgent: async ({}, use) => {
    const stops: Array<() => Promise<void>> = [];
    try {
      await use(async (sessionID, answers) => {
        stops.push(await answerAgentStream(sessionID, answers));
      });
    } finally {
      await Promise.all(stops.map((stop) => stop()));
    }
  },
});
