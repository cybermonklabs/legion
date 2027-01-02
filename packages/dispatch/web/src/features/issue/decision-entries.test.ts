import type { IssueDecisions } from "../../api/node-list";
import { expect, test } from "bun:test";
import type { DecisionLink, IssueAskRow } from "@legion/contracts";
import { graphNode } from "../../__tests__/graph-fixture";
import { decisionBlockId, decisionDocumentId } from "../decision-card/change-anchor";
import {
  type DecisionsRead,
  decisionTextSource,
  isDecisionEntry,
  withEntries,
} from "./decision-entries";

const KEY = "CORE-1";

test("an ask's entry is read as the ask's text, and a decision's as its document's", () => {
  const ask = { node: { id: "ask-1", kind: "ask" } };
  expect(decisionTextSource({ ...ask, question_document: "spec-id" }, "notes-id", KEY)).toEqual({
    document: "spec-id",
    id: "ask-1",
    issue: KEY,
    kind: "ask",
  });
  expect(decisionTextSource({ ...ask, question_document: null }, "notes-id", KEY)).toEqual({
    document: null,
    id: "ask-1",
    issue: KEY,
    kind: "ask",
  });
  expect(decisionTextSource(ask, undefined, KEY)).toEqual({
    document: undefined,
    id: "ask-1",
    issue: KEY,
    kind: "ask",
  });
  expect(
    decisionTextSource({ node: { id: "spec-ref#d1", kind: "block" } }, "spec-id", KEY)
  ).toEqual({ document: "spec-id", id: "spec-id", issue: KEY, kind: "artifact" });
});
