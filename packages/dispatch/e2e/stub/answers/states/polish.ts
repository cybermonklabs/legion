/** State of `e2e/polish.stub.e2e.ts`: one issue of `CORE` that carries the label `frontend` and the
 *  status `todo`, and one open ask of a session on it that offers two options. */
import { defineState } from "../types";

export interface PolishScene {
  readonly ask: string;
  readonly issue: string;
}

/** The session that asks, as the seed acts for it. */
const session = { actor: { id: "e2e-polish", kind: "session" as const }, as: "agent" as const };

export const polishState = defineState({
  id: "polish",
  fixed: {
    issueKey: "CORE-1",
    specId: "5b67bfee-aa13-4c0c-8d76-19c975024bcf",
    askId: "f1a4c21b-dc15-4e36-9f64-0efec0d034ee",
  },
  scene: (ids): PolishScene => ({ ask: ids.askId, issue: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Polish the queue" });
    await api.patchIssue(issue.key, { labels: ["frontend"], status: "todo" });
    const ask = await api.createAsk(
      issue.key,
      { options: [{ label: "Ship" }, { label: "Hold" }], question: "Which option should ship?" },
      session
    );
    const detail = await api.getIssue(issue.key);
    return { issueKey: issue.key, specId: detail.primary_artifact_id, askId: ask.id };
  },
});
