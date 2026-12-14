/** Inventory entries of a markdown family's past-version row, in its state
 *  (`states/past-version.ts`): what an issue's spec page at `?v=1` reads of the issue, its spec,
 *  the spec's text and its first version, and the state of the session that wrote them.
 *
 *  The version's `markdown_tree` is what the row's assertions read: the page draws it and parses
 *  nothing (`VersionView.tsx`). Both texts are the spec's markdown as the server stores it, which
 *  its writer respells from the corpus file the state wrote (`&#126;` for an unpaired tilde, for
 *  one), so `texts.json` holds that stored text under the reading each field is read in. The
 *  shell's reads and the issue's empty lists are the smoke, theme, polish and layout families'
 *  entries that name no id of a state (`rows/past-version.ts`).
 *
 *  The page's hidden live editor opens `/ws/doc/<spec>` behind the version view, and no row reads
 *  what it draws. So the row is served no document entry, and the fixture routes no `/ws/doc` for
 *  it. */
import { agentStates } from "../builders/agents";
import { artifact, artifactText, artifactVersion } from "../builders/artifacts";
import { issueCoverage, issueDetail } from "../builders/issues";
import { defineGetEntry, READS_ASKS } from "../get-entry";
import type { PastVersionState } from "../states/past-version";
import { type StubTreeName, textWithTree } from "../trees";
import type { IdMap, InventoryEntry } from "../types";

export function pastVersionEntries(
  state: PastVersionState,
  def: {
    /** The family, which each entry's id starts with. */
    readonly family: string;
    readonly title: string;
    /** The agent session that wrote the issue and its spec. */
    readonly session: string;
    /** When the issue and the spec's first version were written: a fixed time, which no entry
     *  compares with the server's, since the server mints its own. */
    readonly created: string;
    /** When the spec was made: a fixed time, which no entry compares with the server's. */
    readonly specCreated: string;
    /** The first version's size, its hash and the text's token: fixed values, which no entry
     *  compares with the server's (the token is `minted`). */
    readonly size: number;
    readonly sha256: string;
    readonly token: string;
    /** The spec's stored markdown in the latest reading, which `/text` answers. */
    readonly specText: StubTreeName;
    /** The same markdown in the version reading, which `/versions/1` answers. */
    readonly versionText: StubTreeName;
  }
): readonly InventoryEntry[] {
  const author = { kind: "session", id: def.session } as const;
  const spec = (ids: IdMap) =>
    artifact({
      id: ids.specId,
      issue_key: ids.issueKey,
      ref_key: `${ids.issueKey}/spec`,
      created_by: author,
      created_at: def.specCreated,
      versions: [
        {
          number: 1,
          named: false,
          summary: null,
          authors: [author],
          created_at: def.created,
          size: def.size,
        },
      ],
    });
  return [
    defineGetEntry(state, {
      id: `${def.family}-issue`,
      answer: (ids) =>
        issueDetail({
          key: ids.issueKey,
          title: def.title,
          assignee: "alice",
          created_by: author,
          created_at: def.created,
          updated_at: def.created,
          primary_artifact_id: ids.specId,
          artifacts: [spec(ids).body],
          referenced_by_count: 1,
        }),
      compare: [
        { kind: "value", pointer: "/key" },
        { kind: "value", pointer: "/title" },
        { kind: "value", pointer: "/status" },
        { kind: "value", pointer: "/needs" },
        { kind: "value", pointer: "/primary_artifact_id" },
        { kind: "value", pointer: "/last_seq" },
        { kind: "length", pointer: "/artifacts" },
        { kind: "value", pointer: "/artifacts/0/id" },
        { kind: "value", pointer: "/artifacts/0/versions/0/number" },
      ],
      minted: ["/created_at", "/updated_at"],
      path: (ids) => `/api/v1/issues/${ids.issueKey}`,
    }),
    defineGetEntry(state, {
      id: `${def.family}-issue-coverage`,
      answer: (ids) => issueCoverage({ issue: ids.issueKey, spec_artifact_id: ids.specId }),
      compare: [
        { kind: "value", pointer: "/issue" },
        { kind: "value", pointer: "/spec_artifact_id" },
        { kind: "value", pointer: "/gaps" },
      ],
      path: (ids) => `/api/v1/issues/${ids.issueKey}/coverage`,
    }),
    defineGetEntry(state, {
      id: `${def.family}-artifact`,
      answer: spec,
      compare: [
        { kind: "value", pointer: "/id" },
        { kind: "value", pointer: "/issue_key" },
        { kind: "value", pointer: "/slug" },
        { kind: "value", pointer: "/primary" },
        { kind: "length", pointer: "/versions" },
        { kind: "value", pointer: "/versions/0/number" },
      ],
      minted: ["/created_at", "/versions/0/created_at"],
      path: (ids) => `/api/v1/artifacts/${ids.specId}`,
    }),
    defineGetEntry(state, {
      id: `${def.family}-artifact-text`,
      answer: () =>
        artifactText({
          ...textWithTree("markdown", def.specText),
          token: def.token,
          unsettled: false,
          version: 1,
        }),
      compare: [
        { kind: "value", pointer: "/markdown" },
        { kind: "value", pointer: "/markdown_tree" },
        { kind: "value", pointer: "/version" },
      ],
      minted: ["/token"],
      path: (ids) => `/api/v1/artifacts/${ids.specId}/text`,
      headers: READS_ASKS,
    }),
    defineGetEntry(state, {
      id: `${def.family}-artifact-version`,
      answer: () =>
        artifactVersion({
          ...textWithTree("markdown", def.versionText),
          number: 1,
          named: false,
          summary: null,
          authors: [author],
          created_at: def.created,
          size: def.size,
          sha256: def.sha256,
        }),
      compare: [
        { kind: "value", pointer: "/markdown" },
        { kind: "value", pointer: "/markdown_tree" },
        { kind: "value", pointer: "/number" },
      ],
      minted: ["/created_at"],
      path: (ids) => `/api/v1/artifacts/${ids.specId}/versions/1`,
    }),
    /** The writer's state, which the page's name of it reads: none, as no such session is live. */
    defineGetEntry(state, {
      id: `${def.family}-agent-states`,
      answer: () => agentStates(),
      compare: [
        { kind: "length", pointer: "/items" },
        { kind: "value", pointer: "/total" },
      ],
      path: "/api/v1/agents/states",
      query: { id: def.session },
    }),
  ];
}
