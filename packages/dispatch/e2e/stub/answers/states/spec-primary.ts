/** State of `e2e/spec-primary.stub.e2e.ts`: one issue of a project `SPEC` with a one-paragraph spec
 *  and two open asks of an agent session, one on the issue and one anchored on the spec's opening
 *  word. Both rows read it: the desktop landing and the phone's review panel toggle. */
import { defineState } from "../types";

export interface SpecPrimaryScene {
  readonly issue: string;
}

const session = {
  actor: { id: "e2e-spec-primary", kind: "session" as const },
  as: "agent" as const,
};

export const SPEC_PRIMARY_TITLE = "Keep the document central";

export const specPrimaryState = defineState({
  id: "spec-primary",
  fixed: {
    issueKey: "SPEC-1",
    specId: "505e8832-6e28-4b95-962b-97776402713f",
    specBlockId: "ec8c2c30-b696-4e8b-8d37-26f0645a0fb6",
    plainAskId: "ddd7c2af-0e70-458f-8e23-47df48b9dc4e",
    anchoredAskId: "2f0eeea9-f943-482a-aafa-8279b99687b1",
  },
  scene: (ids): SpecPrimaryScene => ({ issue: ids.issueKey }),
  make: async ({ api }) => {
    await api.createProject({ key: "SPEC", name: "Spec primary" });
    const issue = await api.createIssue({
      project: "SPEC",
      spec: "Primary document content.",
      title: SPEC_PRIMARY_TITLE,
    });
    const plain = await api.createAsk(
      issue.key,
      { question: "Approve the document-first layout?" },
      session
    );
    const anchored = await api.createAsk(
      issue.key,
      { anchor: { artifact: "spec", quote: "Primary" }, question: "Is this opening clear?" },
      session
    );
    const specId = (await api.getIssue(issue.key)).primary_artifact_id;
    const [block] = await api.getArtifactBlocks(specId);
    if (block === undefined) throw new Error(`the spec of ${issue.key} answered no block`);
    return {
      issueKey: issue.key,
      specId,
      specBlockId: block.id,
      plainAskId: plain.id,
      anchoredAskId: anchored.id,
    };
  },
});
