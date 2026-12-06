/** States of `e2e/block-references.stub.e2e.ts`, one for each row: a block of another document
 *  citing a block (`block-references`), two paragraphs of one spec citing an issue
 *  (`block-references-cited-twice`), and a comment citing two blocks of the document on screen
 *  (`block-references-comment`). Every write is the API's; no state makes an issue under a
 *  parent. */
import { defineState, type StateHarness } from "../types";

/** The id of the block of `artifactId` whose markdown is exactly `text`, found as
 *  `e2e/editor.ts#blockId` finds it: a paragraph's id is a minted UUID, which `encodeBlockId`
 *  writes unchanged, so the id is also its `#b-` fragment. */
async function blockIdOf(
  api: StateHarness["api"],
  artifactId: string,
  text: string
): Promise<string> {
  const { markdown } = await api.getArtifactText(artifactId);
  const blocks = await api.getArtifactBlocks(artifactId);
  const block = blocks.find((candidate) => markdown.slice(candidate.from, candidate.to) === text);
  if (block === undefined) {
    throw new Error(`no block of ${artifactId} reads ${JSON.stringify(text)}: ${markdown}`);
  }
  return block.id;
}

/** Refuses a document whose slug is not the one the rows' addresses name. */
function expectSlug(artifact: { readonly slug: string }, slug: string): void {
  if (artifact.slug !== slug)
    throw new Error(`a document took the slug ${artifact.slug}, not ${slug}`);
}

/** The paragraph of `decisions.md` that cites the plan's block, by its address. */
function citingParagraph(issueKey: string, citedBlockId: string): string {
  return `Decided: dispatch://${issueKey}/artifact/plan-md#b-${citedBlockId} holds.`;
}

export interface BlockReferencesScene {
  readonly citing: string;
  readonly issue: string;
  readonly paragraph: string;
}

/** One document citing a block of another, both on one issue. */
export const blockReferencesState = defineState({
  id: "block-references",
  fixed: {
    issueKey: "CORE-1",
    specId: "71630e91-400a-416a-aa06-afe9f2a89145",
    planId: "5b984fc4-e644-442c-aa58-47ad23cd9e3e",
    decisionsId: "57b4173e-5530-448a-afd0-af7f13a478c3",
    introBlockId: "66800de6-ee7c-4ed9-bbcf-e5bae315870a",
    citedBlockId: "83610cae-93f6-4c6d-afad-5109794f1f92",
    citingBlockId: "49514db7-f4a2-46c9-903a-c78866894a96",
  },
  scene: (ids): BlockReferencesScene => ({
    citing: ids.citingBlockId,
    issue: ids.issueKey,
    paragraph: citingParagraph(ids.issueKey, ids.citedBlockId),
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Block references" });
    const plan = await api.createIssueArtifact(issue.key, {
      content: "Intro.\n\nShip the block graph first.\n",
      name: "plan.md",
    });
    expectSlug(plan.artifact, "plan-md");
    const planBlocks = await api.getArtifactBlocks(plan.artifact.id);
    const cited = await blockIdOf(api, plan.artifact.id, "Ship the block graph first.");
    const paragraph = citingParagraph(issue.key, cited);
    const decisions = await api.createIssueArtifact(issue.key, {
      content: `Context.\n\n${paragraph}\n`,
      name: "decisions.md",
    });
    expectSlug(decisions.artifact, "decisions-md");
    const [intro] = planBlocks;
    if (intro === undefined) throw new Error(`the plan of ${issue.key} answered no block`);
    return {
      issueKey: issue.key,
      specId: (await api.getIssue(issue.key)).primary_artifact_id,
      planId: plan.artifact.id,
      decisionsId: decisions.artifact.id,
      introBlockId: intro.id,
      citedBlockId: cited,
      citingBlockId: await blockIdOf(api, decisions.artifact.id, paragraph),
    };
  },
});

export interface BlockReferencesTwiceScene {
  readonly first: string;
  readonly firstId: string;
  readonly second: string;
  readonly secondId: string;
  readonly source: string;
  readonly target: string;
}

/** The two paragraphs of the source's spec, each citing the target once. */
function citingSentences(targetKey: string): { first: string; second: string } {
  return {
    first: `First, dispatch://${targetKey} decides it.`,
    second: `Then dispatch://${targetKey} ships it.`,
  };
}

/** Two paragraphs of one document version citing one issue. The version is read where the state
 *  is made: the row is about what the panel draws, not about what it was. */
export const blockReferencesTwiceState = defineState({
  id: "block-references-cited-twice",
  fixed: {
    targetKey: "CORE-1",
    targetSpecId: "4dcb3ab9-0f65-422c-b107-694aa481ad4f",
    sourceKey: "CORE-2",
    sourceSpecId: "359b8b10-fe2a-4f31-afbc-252e84488f9d",
    firstBlockId: "632faf98-949e-491f-8c9a-e6ba9730d90b",
    secondBlockId: "7344701e-2fb0-4425-9187-1b6d2b7bd19d",
  },
  scene: (ids): BlockReferencesTwiceScene => ({
    ...citingSentences(ids.targetKey),
    firstId: ids.firstBlockId,
    secondId: ids.secondBlockId,
    source: ids.sourceKey,
    target: ids.targetKey,
  }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const target = await api.createIssue({ project: "CORE", title: "Cited twice" });
    const { first, second } = citingSentences(target.key);
    const source = await api.createIssue({
      project: "CORE",
      spec: `${first}\n\n${second}\n`,
      title: "Citing source",
    });
    const sourceSpecId = source.primary_artifact_id;
    const versions = (await api.getArtifact(sourceSpecId)).versions ?? [];
    const latest = Math.max(...versions.map((version) => version.number));
    if (latest !== 1)
      throw new Error(`the spec of ${source.key} stands at version ${latest}, not 1`);
    return {
      targetKey: target.key,
      targetSpecId: (await api.getIssue(target.key)).primary_artifact_id,
      sourceKey: source.key,
      sourceSpecId,
      firstBlockId: await blockIdOf(api, sourceSpecId, first),
      secondBlockId: await blockIdOf(api, sourceSpecId, second),
    };
  },
});

export interface BlockReferencesCommentScene {
  readonly hold: string;
  readonly issue: string;
  readonly ship: string;
}

/** The two callouts' addresses as the comment cites them and each row's link carries them:
 *  `encodeBlockId` writes `_` as %5F. */
const SHIP = "#b-ship%5Fit";
const HOLD = "#b-hold%5Fline";

/** One comment citing two blocks of the document on screen. */
export const blockReferencesCommentState = defineState({
  id: "block-references-comment",
  fixed: {
    issueKey: "CORE-1",
    specId: "e467a309-4f03-428f-a8d0-552a183335bc",
    planId: "e60eb231-2293-4b74-8b1f-c2fc90376e0c",
    shipParagraphId: "8449f5fa-2d48-40d1-8f72-9c8cea402217",
    holdParagraphId: "5ec58086-aad9-4960-aabc-a6f706a52e92",
    commentId: "d91b7e7f-d593-4310-9fad-89c5589f2186",
  },
  scene: (ids): BlockReferencesCommentScene => ({ hold: HOLD, issue: ids.issueKey, ship: SHIP }),
  make: async ({ api }) => {
    await api.createProject({ key: "CORE", name: "Core" });
    const issue = await api.createIssue({ project: "CORE", title: "Two blocks cited" });
    const callout = (id: string, text: string) =>
      `:::callout{#${id} kind="note" title=""}\n${text}\n:::`;
    const plan = await api.createIssueArtifact(issue.key, {
      content: `${callout("ship_it", "Ship the block graph.")}\n\n${callout("hold_line", "Hold the line.")}\n`,
      name: "plan.md",
    });
    expectSlug(plan.artifact, "plan-md");
    const doc = `dispatch://${issue.key}/artifact/plan-md`;
    const comment = await api.createComment(issue.key, {
      body: `Ship per ${doc}${SHIP}, hold per ${doc}${HOLD}.`,
    });
    // Each callout's paragraph, in document order, under the callout ids the markdown names.
    const paragraphs = (await api.getArtifactBlocks(plan.artifact.id)).filter(
      (block) => block.type === "paragraph"
    );
    const [ship, hold] = paragraphs;
    if (ship === undefined || hold === undefined) {
      throw new Error(`the plan of ${issue.key} answered ${paragraphs.length} paragraphs, not 2`);
    }
    return {
      issueKey: issue.key,
      specId: (await api.getIssue(issue.key)).primary_artifact_id,
      planId: plan.artifact.id,
      shipParagraphId: ship.id,
      holdParagraphId: hold.id,
      commentId: comment.id,
    };
  },
});
