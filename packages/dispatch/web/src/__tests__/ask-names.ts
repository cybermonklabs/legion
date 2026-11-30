/**
 * The page's names read for the asks a test's labels draw.
 *
 * A label names an ask from one batched read (`api/queries.ts`'s `referenceNameQuery`:
 * `GET /api/v1/reference-targets` with `ask_leading_blocks`), not from the ask's own read, which
 * only a card makes (INFRA-6706). A test that draws an ask's label answers that read here.
 */

import { spyOn } from "bun:test";

import { api } from "../api/client";
import type { DisplayTree, ReferenceTarget } from "../api/types";

/** The member the names read answers for an ask that stands: its question as its name, and,
 *  where the test gives one, the tree of its question's leading blocks. A label draws its title
 *  from the tree, and from the name where there is none, as it drew from an ask read's
 *  `question_tree` and `question`; a question under 240 runes is sent whole by the server. */
export function askNameMember(ref: string, question: string, tree?: DisplayTree): ReferenceTarget {
  return { gone: false, kind: "ask", name: question, ref, text_tree: tree };
}

/** The member the names read answers for an ask reference nothing answers to now. */
export function goneAskMember(ref: string): ReferenceTarget {
  return { gone: true, kind: "ask", name: "", ref };
}

/** Answers every names read: each reference `memberOf` answers is named by that member, and every
 *  other is gone, as the server answers an ask the reader cannot see. The caller restores the
 *  spy. */
export function answerAskNames(memberOf: (ref: string) => ReferenceTarget | undefined) {
  return spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => memberOf(ref) ?? goneAskMember(ref)),
  }));
}
