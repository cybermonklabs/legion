/** The state a markdown family's past-version row reads (`strikethrough`, `emphasis-beside-a-tilde`,
 *  `leaf-marks`, `indented-code-whitespace-lines`): one issue of `CORE` whose spec an agent session
 *  wrote from one document of the pmdoc fixture table, at its first version. Each family's seed
 *  was this, with its own corpus file, title and session. */
import { fixture } from "../../../../web/src/__tests__/pmdoc-fixtures";
import { defineState, type IdMap, type StateDefinition } from "../types";

export interface PastVersionScene {
  readonly issue: string;
}

/** The issue and its spec. */
export interface PastVersionIds extends IdMap {
  readonly issueKey: string;
  readonly specId: string;
}

export type PastVersionState = StateDefinition<PastVersionIds, PastVersionScene>;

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
    },
    scene: (ids) => ({ issue: ids.issueKey }),
    make: async ({ api }) => {
      await api.createProject({ key: "CORE", name: "Core" });
      const issue = await api.createIssue(
        { project: "CORE", spec: document.markdown, title: def.title },
        { actor: { kind: "session", id: def.session }, as: "agent" }
      );
      const specId = (await api.getIssue(issue.key)).primary_artifact_id;
      return { issueKey: issue.key, specId };
    },
  });
}
