import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, waitFor } from "@testing-library/react";
import { MemoryRouter } from "react-router-dom";

import { api } from "../../../api/client";
import { artifactBlocksQuery, issueCoverageQuery, issueResultsQuery } from "../../../api/queries";
import type { DisplayTree } from "../../../api/types";
import { KEY } from "../../decision-card/decision-fixture";
import { MarginProvider } from "../../margin/margin-context";
import { loadedEngine } from "../../refs/engine-state";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { ReferenceNamesProvider } from "../../refs/reference-names";
import { KeymapProvider } from "../../shell/KeymapProvider";
import { issueTree, READER } from "../decisions-filter/decisions-fixtures";
import { DocumentStages } from "../document-stage";
import { FocusedNodeProvider } from "../focused-node";
import { OutlineRequestProvider } from "../outline-request";
import { EMPTY_STATE_LINES } from "../page-words";
import { presetView } from "../presets";
import { publishedNames } from "../projection-fixture";
import { NO_FAILED_READS } from "../tree-read-state";
import { treeDocumentIds } from "../useIssueTree";
import { SpecFilterBody } from "./SpecFilterBody";
import {
  coverageRead,
  decision,
  decisionNode,
  decisionsRead,
  issueDetails,
  shaped,
  statement,
  statementRef,
} from "./spec-fixtures";

test("a mounted because line rereads a drawn opener on the real engine-load notification", async () => {
  expect(loadedEngine()).toBeUndefined();
  const text = ":::note\nThe decision's words.";
  const tree: DisplayTree = {
    type: "doc",
    content: [
      { type: "paragraph", content: [{ type: "text", text: ":::note" }] },
      { type: "paragraph", content: [{ type: "text", text: "The decision's words." }] },
    ],
  };
  const issue = issueDetails();
  const root = issueTree([statement("r1"), decisionNode("d1", { text, tree })]);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Number.POSITIVE_INFINITY } },
  });
  const made = decisionsRead([
    decision({
      block_id: "d1",
      kind: "agent",
      links: [shaped(statementRef("r1"))],
      text,
      text_tree: tree,
    }),
  ]);
  client.setQueryData(["decisions", KEY], made);
  client.setQueryData(issueResultsQuery(KEY).queryKey, {
    checks: [],
    issue: KEY,
    verification_artifact_id: "",
  });
  client.setQueryData(issueCoverageQuery(KEY).queryKey, coverageRead([]));
  client.setQueryData(["asks", KEY], []);
  for (const id of treeDocumentIds(issue))
    client.setQueryData(artifactBlocksQuery(id).queryKey, []);
  const reads = [
    spyOn(api, "getIssueDecisions").mockResolvedValue(made),
    spyOn(api, "getIssueResults").mockResolvedValue({
      checks: [],
      issue: KEY,
      verification_artifact_id: "",
    }),
    spyOn(api, "getIssueCoverage").mockResolvedValue(coverageRead([])),
    spyOn(api, "listIssueAsks").mockResolvedValue([]),
    spyOn(api, "getArtifactBlocks").mockResolvedValue([]),
  ];
  const view = render(
    <QueryClientProvider client={client}>
      <ReferenceNamesProvider>
        <MemoryRouter>
          <KeymapProvider>
            <MarginProvider>
              <OutlineRequestProvider>
                <FocusedNodeProvider>
                  <DocumentStages>
                    <SpecFilterBody
                      context={new Set()}
                      counts={undefined}
                      emptyLine={EMPTY_STATE_LINES.spec}
                      holdsEscape={false}
                      issue={issue}
                      namesLine={NO_FAILED_READS}
                      onEditing={() => {}}
                      published={publishedNames(new Map())}
                      reader={READER}
                      readsSettled
                      root={root}
                      view={presetView(root, "spec", "", new Set()).root}
                    />
                  </DocumentStages>
                </FocusedNodeProvider>
              </OutlineRequestProvider>
            </MarginProvider>
          </KeymapProvider>
        </MemoryRouter>
      </ReferenceNamesProvider>
    </QueryClientProvider>
  );
  const because = () => view.container.querySelector("[data-spec-because]")?.textContent ?? "";
  try {
    expect(because()).toContain(":::note");
    await act(async () => {
      await warmMarkdownRenderer();
    });
    await waitFor(() => expect(because()).not.toContain(":::"));
  } finally {
    view.unmount();
    client.clear();
    for (const read of reads) read.mockRestore();
  }
});
