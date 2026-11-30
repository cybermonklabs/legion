/**
 * The page's names read for the targets a test's labels draw.
 *
 * Every label names its target from one batched read (`api/queries.ts`'s `referenceNameQuery`:
 * `GET /api/v1/reference-targets?leading_blocks=true`), not from the target's own record read,
 * which only a card makes (INFRA-6706). A test that draws a label answers that read here.
 */

import { spyOn } from "bun:test";

import { api } from "../api/client";
import type { Actor, Artifact, DisplayTree, ReferenceTarget } from "../api/types";

/** The member the names read answers for an ask that stands: its question as its name, and,
 *  where the test gives one, the tree of its question's leading blocks. */
export function askNameMember(ref: string, question: string, tree?: DisplayTree): ReferenceTarget {
  return { gone: false, kind: "ask", name: question, ref, text_tree: tree };
}

/** The member the names read answers for an issue (and its tabs and spec) that stands. */
export function issueNameMember(ref: string, title: string): ReferenceTarget {
  return { gone: false, kind: "issue", name: title, ref };
}

/** The member the names read answers for a document (issue, project or agent) that stands. */
export function documentNameMember(
  ref: string,
  name: string,
  options: { readonly kind?: Artifact["kind"]; readonly latestVersion?: number } = {}
): ReferenceTarget {
  return {
    artifact_kind: options.kind ?? "doc",
    gone: false,
    kind: "artifact",
    latest_version: options.latestVersion,
    name,
    ref,
  };
}

/** The member the names read answers for an architecture component that stands. */
export function componentNameMember(ref: string, title: string): ReferenceTarget {
  return { gone: false, kind: "component", name: title, ref };
}

/** The member the names read answers for a comment or issue message, standing or deleted. */
export function postNameMember(
  kind: "comment" | "message",
  ref: string,
  body: string,
  options: {
    readonly deletedAt?: string;
    readonly deletedBy?: Actor;
    readonly editedAt?: string;
    readonly tree?: DisplayTree;
  } = {}
): ReferenceTarget {
  return {
    deleted_at: options.deletedAt,
    deleted_by: options.deletedBy,
    edited_at: options.editedAt,
    gone: false,
    kind,
    name: options.deletedAt === undefined ? body : "",
    ref,
    text_tree: options.deletedAt === undefined ? options.tree : undefined,
  };
}

/** The member the names read answers for a block, standing or gone. */
export function blockNameMember(
  ref: string,
  text: string,
  options: {
    readonly deletedAt?: string;
    readonly deletedBy?: Actor;
    readonly editedAt?: string;
    readonly gone?: boolean;
    readonly tree?: DisplayTree;
  } = {}
): ReferenceTarget {
  return {
    deleted_at: options.deletedAt,
    deleted_by: options.deletedBy,
    edited_at: options.editedAt,
    gone: options.gone ?? false,
    kind: "block",
    name: options.gone ? "" : text,
    ref,
    text_tree: options.gone ? undefined : options.tree,
  };
}

/** The member the names read answers for a reference nothing answers to now. */
export function goneReferenceMember(ref: string, kind = ""): ReferenceTarget {
  return { gone: true, kind, name: "", ref };
}

/** The member the names read answers for an ask reference nothing answers to now. */
export function goneAskMember(ref: string): ReferenceTarget {
  return goneReferenceMember(ref, "ask");
}

/** Answers every names read: each reference `memberOf` answers is named by that member, and every
 *  other is gone, as the server answers a target the reader cannot see. The caller restores the
 *  spy. */
export function answerReferenceNames(
  memberOf: (ref: string) => ReferenceTarget | undefined,
  goneKind = ""
) {
  return spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => memberOf(ref) ?? goneReferenceMember(ref, goneKind)),
  }));
}

/** Answers every names read for ask labels; every unnamed reference is answered as a gone ask. */
export function answerAskNames(memberOf: (ref: string) => ReferenceTarget | undefined) {
  return answerReferenceNames(memberOf, "ask");
}
