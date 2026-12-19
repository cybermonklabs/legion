/** States of `e2e/project.stub.e2e.ts`, each the file's own seed, through the API.
 *
 *  `project-phone` is one labelled todo issue and one project document; `project-filter` one
 *  issue, under a search of 1,000 characters; `project-references` a document of `CORE-1` citing
 *  the project document Design notes, which cites a document of `CORE-2`, and a comment on
 *  `CORE-1` citing Design notes too; `project-bands` an issue in progress and one done;
 *  `project-long-title` one issue whose title runs well past a row. */
import { defineState, type StateHarness } from "../types";

/** The session that comments, as the seed acts for it. */
const session = { actor: { id: "e2e-project", kind: "session" as const }, as: "agent" as const };

export interface ProjectScene {
  readonly project: string;
}

export const projectPhoneState = defineState({
  id: "project-phone",
  fixed: {
    issueKey: "CORE-1",
    specId: "edf7d70d-a501-437d-89ba-572651e60602",
    documentId: "480f3a75-e046-46a1-94c5-95dbe2b2a6c4",
  },
  scene: (): ProjectScene => ({ project: "CORE" }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const todo = await api.createIssue({ project: "CORE", title: "Needs attention" });
    await api.patchIssue(todo.key, { labels: ["frontend"], status: "todo" });
    const document = await api.createProjectDocument("CORE", {
      content: "# Design notes\n",
      name: "Design notes",
    });
    return {
      issueKey: todo.key,
      specId: todo.primary_artifact_id,
      documentId: document.artifact.id,
    };
  },
});

export interface ProjectFilterScene {
  readonly project: string;
  readonly query: string;
}

export const projectFilterState = defineState({
  id: "project-filter",
  fixed: {
    issueKey: "CORE-1",
    specId: "29297018-c7ac-4d30-ae91-c95ca5e6a653",
  },
  scene: (): ProjectFilterScene => ({ project: "CORE", query: "x".repeat(1_000) }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Core work" });
    return { issueKey: issue.key, specId: issue.primary_artifact_id };
  },
});

export interface ProjectReferencesScene {
  readonly issue: string;
}

/** The one block of a document, read through the API. */
async function firstBlock(api: StateHarness["api"], artifactId: string): Promise<string> {
  const [block] = await api.getArtifactBlocks(artifactId);
  if (block === undefined) throw new Error(`document ${artifactId} answered no block`);
  return block.id;
}

export const projectReferencesState = defineState({
  id: "project-references",
  fixed: {
    issueKey: "CORE-1",
    specId: "c3444960-6611-4985-bc0f-bd2b458fbb96",
    sourceDocId: "4ad4e794-0824-4956-abe2-fc2055a44ce4",
    sourceBlockId: "56e61614-e981-41b2-911e-b1d683fa6bcb",
    relatedKey: "CORE-2",
    relatedSpecId: "033029e5-925e-427a-9eb1-4994493dbdae",
    diagramId: "2091953b-59ad-4a16-ac44-d051cc39b184",
    notesId: "3e6ea2b3-2fad-4c40-ba9a-0f2cfad6e798",
    notesBlockId: "791e778e-a37b-4a66-bfc0-a71aa0642170",
    commentId: "20725c59-3598-4b4f-aadd-f292f9555b24",
  },
  scene: (ids): ProjectReferencesScene => ({ issue: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Reference source" });
    const related = await api.createIssue({ project: "CORE", title: "Referenced artifact" });
    const source = await api.createIssueArtifact(issue.key, {
      content: "See dispatch://CORE/artifact/design-notes",
      name: "Source doc",
    });
    const diagram = await api.createIssueArtifact(related.key, {
      content: "diagram",
      name: "Diagram",
    });
    const notes = await api.createProjectDocument("CORE", {
      content: `See dispatch://${related.key}/artifact/diagram`,
      name: "Design notes",
    });
    const comment = await api.createComment(
      issue.key,
      { body: "See dispatch://CORE/artifact/design-notes" },
      session
    );
    return {
      issueKey: issue.key,
      specId: issue.primary_artifact_id,
      sourceDocId: source.artifact.id,
      sourceBlockId: await firstBlock(api, source.artifact.id),
      relatedKey: related.key,
      relatedSpecId: related.primary_artifact_id,
      diagramId: diagram.artifact.id,
      notesId: notes.artifact.id,
      notesBlockId: await firstBlock(api, notes.artifact.id),
      commentId: comment.id,
    };
  },
});

export interface ProjectBandsScene {
  readonly project: string;
  readonly shipped: string;
}

export const projectBandsState = defineState({
  id: "project-bands",
  fixed: {
    open: "CORE-1",
    openSpecId: "afac590e-9fac-4ff0-9751-3e42d80b1677",
    shipped: "CORE-2",
    shippedSpecId: "4ff972d4-8a93-422f-a201-6af249fb5bf0",
  },
  scene: (ids): ProjectBandsScene => ({ project: "CORE", shipped: ids.shipped }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const open = await api.createIssue({ project: "CORE", title: "Still open" });
    await api.patchIssue(open.key, { status: "in_progress" });
    const shipped = await api.createIssue({ project: "CORE", title: "Already shipped" });
    await api.patchIssue(shipped.key, { status: "done" });
    return {
      open: open.key,
      openSpecId: open.primary_artifact_id,
      shipped: shipped.key,
      shippedSpecId: shipped.primary_artifact_id,
    };
  },
});

export interface ProjectLongTitleScene {
  readonly issue: string;
  readonly project: string;
  readonly title: string;
}

/** A title that runs well past a row. */
export const LONG_TITLE =
  "Smoke rig checkpoints 5 and 7 assert the retired commit-identity and handoff-cleanup design: implementer+ses_identity, Legion-Session trailer, and the reviewer App authoring the .legion/ deletion";

export const projectLongTitleState = defineState({
  id: "project-long-title",
  fixed: {
    issueKey: "CORE-1",
    specId: "cae804c5-3a06-4a46-acfa-57d58dd6f026",
  },
  scene: (ids): ProjectLongTitleScene => ({
    issue: ids.issueKey,
    project: "CORE",
    title: LONG_TITLE,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: LONG_TITLE });
    await api.patchIssue(issue.key, { labels: ["smoke"], priority: 2, status: "todo" });
    return { issueKey: issue.key, specId: issue.primary_artifact_id };
  },
});
