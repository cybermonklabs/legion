/** The state a markdown family's past-version row reads (`strikethrough`, `emphasis-beside-a-tilde`,
 *  `leaf-marks`, `indented-code-whitespace-lines`): one issue of `CORE` whose spec an agent session
 *  wrote from one document of the pmdoc fixture table, at its first version. Each family's seed
 *  was this, with its own corpus file, title and session.
 *
 *  The row opens the spec at `?v=1`, which draws the version's tree, while the page's live editor
 *  still syncs the spec's document over `/ws/doc/<spec>` behind it (`ProofDocument.tsx` admits the
 *  editor on every mount). That document carries the block ids `GET /api/v1/artifacts/{id}/blocks`
 *  answers, in order, under the keys `block0`, `block1`, ... (`pastVersionBlockIds`): the server's
 *  in the value test, and in the browser the fixture table's own (`pm_json`'s `b-000001`, ...),
 *  since the row reads no `/blocks` and its recording held no block id. */
import { fixture } from "../../../../web/src/__tests__/pmdoc-fixtures";
import { extractBlockIds } from "../builders/doc";
import { defineState, type IdMap, type StateDefinition } from "../types";

export interface PastVersionScene {
  readonly issue: string;
}

/** The issue, its spec, and the spec's block ids under `block0`, `block1`, ... */
export interface PastVersionIds extends IdMap {
  readonly issueKey: string;
  readonly specId: string;
}

export type PastVersionState = StateDefinition<PastVersionIds, PastVersionScene>;

function blockIdMap(blockIds: readonly string[]): Record<string, string> {
  return Object.fromEntries(blockIds.map((id, index) => [`block${index}`, id]));
}

/** The spec's block ids of `ids`, in the order `/blocks` lists them. */
export function pastVersionBlockIds(ids: IdMap): string[] {
  const blockIds: string[] = [];
  for (let index = 0; ; index += 1) {
    const id = ids[`block${index}`];
    if (id === undefined) return blockIds;
    blockIds.push(id);
  }
}

export function pastVersionState(def: {
  readonly id: string;
  /** The fixture table's name of the document the spec is written from. */
  readonly corpus: string;
  readonly title: string;
  /** The agent session that writes the issue. */
  readonly session: string;
  /** The spec's id the row's recording saw. */
  readonly specId: string;
}): PastVersionState {
  const document = fixture(def.corpus);
  return defineState<PastVersionIds, PastVersionScene>({
    id: def.id,
    fixed: {
      issueKey: "CORE-1",
      specId: def.specId,
      ...blockIdMap(extractBlockIds(document.pm_json)),
    },
    scene: (ids) => ({ issue: ids.issueKey }),
    make: async ({ api }) => {
      await api.createProject({ key: "CORE", name: "Core" });
      const issue = await api.createIssue(
        { project: "CORE", spec: document.markdown, title: def.title },
        { actor: { kind: "session", id: def.session }, as: "agent" }
      );
      const specId = (await api.getIssue(issue.key)).primary_artifact_id;
      const blocks = await api.getArtifactBlocks(specId);
      return {
        issueKey: issue.key,
        specId,
        ...blockIdMap(blocks.map((block) => block.id)),
      };
    },
  });
}
