import { createIssueArtifact } from "../../api";
import { requirement, seedOwner } from "./shape";

/** Chosen outcomes and independent controls; neither side is labelled a production record. */
export const HELD_OUTCOMES = {
  D1: { chosen: "criterion write only in node mode", control: "document-mode criterion write" },
  D2: { chosen: "Lens on every admitted kind", control: "one admitted kind omitted" },
  D3: {
    chosen: "producer-less statements excluded from Conversation",
    control: "producer-less statement under issue",
  },
  D4: { chosen: "eligible-result commit", control: "newest retracted-result commit" },
  D5: { chosen: "document-mode body read-only", control: "whole-document node editor" },
  D6: { chosen: "allocated-frame margin switch", control: "window-width margin switch" },
  D7: {
    chosen: "no Comment on author-only or child row",
    control: "Comment on either ineligible kind",
  },
  D8: {
    chosen: "children initially folded at every width",
    control: "children initially expanded",
  },
  D9: { chosen: "neutral kind word and shape", control: "kind-coloured mark" },
  D10: { chosen: "shared app-wide Inter", control: "new-page-only Inter" },
  D11: {
    chosen: "reserved attribution and status lines",
    control: "one-line attribution at every width",
  },
  D12: { chosen: "whole visible phone memo", control: "memo moved into Outline sheet" },
} as const;

export async function seedHeldOutcomes() {
  const owner = await seedOwner("HELD", requirement("r-one", "Amber has no recorded producer."));
  const graphOnly = await createIssueArtifact(owner.key, {
    content: "Synthetic graph-only prose.\n",
    name: "notes.md",
  });
  return { ...owner, graphOnly: graphOnly.artifact, outcomes: HELD_OUTCOMES };
}
