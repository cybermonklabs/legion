/** States of `e2e/nav.stub.e2e.ts`: the issue tabs and the rail's New issue button read `nav`, the
 *  Inbox badge of a phone reads `nav-badge`. */
import { defineState } from "../types";

export interface NavScene {
  readonly issueKey: string;
  readonly issueTitle: string;
  readonly project: string;
}

/** `ARC` sorts first in the project list the create dialog falls back to, so only the route's own
 *  project can make that dialog's selector read `CORE`. `CORE-2` is made under `CORE-1`, so a
 *  write on `CORE-2` changes `CORE-1`'s children (plan D5, D7). */
export const navState = defineState({
  id: "nav",
  fixed: {
    issueKey: "CORE-1",
    childKey: "CORE-2",
    specId: "ac0987f9-2605-47c0-9f98-c84bc4b98226",
    childSpecId: "aaab9b62-2af5-4d0f-af0a-269def071acf",
  },
  relations: (ids) => ({ ancestors: { [ids.childKey]: [ids.issueKey] } }),
  scene: (ids): NavScene => ({
    issueKey: ids.issueKey,
    issueTitle: "Ship the release",
    project: "CORE",
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "ARC", name: "Archive" });
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Ship the release" });
    const child = await api.createIssue({
      parent: issue.key,
      project: "CORE",
      title: "Child task",
    });
    const [detail, childDetail] = await Promise.all([
      api.getIssue(issue.key),
      api.getIssue(child.key),
    ]);
    return {
      issueKey: issue.key,
      childKey: child.key,
      specId: detail.primary_artifact_id,
      childSpecId: childDetail.primary_artifact_id,
    };
  },
});

export interface NavBadgeScene {
  readonly asks: number;
  readonly issueKey: string;
}

/** The session that asks, as the seed acts for it. */
const session = { actor: { id: "e2e-nav", kind: "session" as const }, as: "agent" as const };

/** One open ask, which is the count both badges carry. */
export const navBadgeState = defineState({
  id: "nav-badge",
  fixed: {
    issueKey: "CORE-1",
    askId: "adb6fe0f-252b-49ed-8f80-bb86b661a25d",
  },
  scene: (ids): NavBadgeScene => ({ asks: 1, issueKey: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Badge colour" });
    const ask = await api.createAsk(issue.key, { question: "Which colour?" }, session);
    return { issueKey: issue.key, askId: ask.id };
  },
});
