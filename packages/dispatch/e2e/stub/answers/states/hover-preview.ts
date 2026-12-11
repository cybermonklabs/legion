/** State of `e2e/hover-preview.stub.e2e.ts`: the one reference its rows read, a comment of a
 *  session on `CORE-2` naming `CORE-1`, a todo issue of priority 1 labelled `ui` whose spec the
 *  preview card quotes. Its spec read mark is already held when the board row follows the card. */
import { defineState } from "../types";

export interface HoverPreviewScene {
  readonly source: string;
  readonly target: string;
}

/** The session that comments, as the seed acts for it. */
const agent = {
  actor: { id: "e2e-hover-agent", kind: "session" as const },
  as: "agent" as const,
};

export const hoverPreviewState = defineState({
  id: "hover-preview",
  fixed: {
    target: "CORE-1",
    targetSpecId: "e22e3d64-d685-4818-9a61-0ffd4abd20f2",
    targetSpecBlockId: "f253f6b2-1650-4d94-8c2f-11053ba858b6",
    source: "CORE-2",
    sourceSpecId: "65cff1ef-2c32-438a-8212-ad46f534cc3a",
    commentId: "dce33987-f6a6-4ca9-af4e-7b825abcd596",
  },
  scene: (ids): HoverPreviewScene => ({ source: ids.source, target: ids.target }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const target = await api.createIssue({
      project: "CORE",
      spec: "The target's spec explains what hovering should reveal about it.",
      title: "Hover target",
    });
    await api.patchIssue(target.key, { labels: ["ui"], priority: 1, status: "todo" });
    const source = await api.createIssue({ project: "CORE", title: "Hover source" });
    const comment = await api.createComment(
      source.key,
      { body: `See dispatch://${target.key} for context.` },
      agent
    );
    const [block] = await api.getArtifactBlocks(target.primary_artifact_id);
    if (block === undefined) throw new Error(`the spec of ${target.key} answered no block`);
    // The board row opens the target's Spec tab but does not test its automatic read mark.
    await api.putDocumentRead(
      target.primary_artifact_id,
      await api.latestVersion(target.primary_artifact_id)
    );
    return {
      target: target.key,
      targetSpecId: target.primary_artifact_id,
      targetSpecBlockId: block.id,
      source: source.key,
      sourceSpecId: source.primary_artifact_id,
      commentId: comment.id,
    };
  },
});
