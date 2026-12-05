/** State of `c-readback`'s four rows (`rows/readback.ts`): one project, one issue, one open ask. */
import { defineState } from "../types";

export interface ReadbackScene {
  readonly issueKey: string;
  readonly askId: string;
}

export const readbackState = defineState({
  id: "readback",
  fixed: {
    issueKey: "CORE-1",
    askId: "00000000-0000-4000-8000-000000000041",
  },
  scene: (ids): ReadbackScene => ({
    issueKey: ids.issueKey,
    askId: ids.askId,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({
      assignee: "alice",
      project: "CORE",
      title: "Readback issue",
    });
    const ask = await api.createAsk(
      issue.key,
      { question: "Ship the read-back guard?" },
      { as: "agent" }
    );
    return {
      issueKey: issue.key,
      askId: ask.id,
    };
  },
});
