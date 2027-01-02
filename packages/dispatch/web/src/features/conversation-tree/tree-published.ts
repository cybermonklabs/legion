import { useMemo } from "react";
import { citedReferences } from "../issue-page/row-references";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import {
  NOTHING_PUBLISHED,
  type PublishedReferences,
  type ReferenceNameReading,
  usePublishReferenceNames,
} from "../refs/reference-names";
import { parseNodeReference } from "../refs/routes";
import { WHOLE_TEXT } from "../refs/task-comments";
import type { ConversationNode } from "./conversation-wire";

const POSTS: Readonly<Record<string, true>> = { ask: true, comment: true, message: true };

function readingOf(post: ConversationNode): ReferenceNameReading {
  const author = post.author[0];
  const cited = author === undefined ? {} : { author };
  return post.text_tree === undefined
    ? { cited, words: post.text }
    : { cited, taskComments: WHOLE_TEXT, tree: post.text_tree };
}

function textsOf(node: ConversationNode): readonly (readonly [string, boolean])[] {
  return [
    [node.text, false],
    [node.answer?.text ?? "", true],
    [node.resolution?.reason ?? "", true],
  ];
}

export function treeReferenceNames(
  issueKey: string,
  nodes: readonly ConversationNode[]
): PublishedReferences {
  const posts = new Map<string, ConversationNode>();
  for (const node of nodes) {
    if (POSTS[node.kind] === true) posts.set(`${node.kind}/${node.id}`, node);
  }
  if (posts.size === 0) return NOTHING_PUBLISHED;
  const readings = new Map<string, ReferenceNameReading>();
  const deleted = new Map<string, PostDeletion>();
  const edited = new Set<string>();
  for (const node of nodes) {
    for (const [text, wholeText] of textsOf(node)) {
      if (!text.includes("://")) continue;
      for (const reference of citedReferences(text, { wholeText })) {
        if (readings.has(reference)) continue;
        const route = parseNodeReference(reference);
        if (route?.kind !== "ask" && route?.kind !== "comment" && route?.kind !== "message") {
          continue;
        }
        const post = posts.get(`${route.kind}/${route.id}`);
        if (
          post === undefined ||
          route.block !== undefined ||
          route.key !== (post.issue ?? issueKey)
        ) {
          continue;
        }
        readings.set(reference, readingOf(post));
        const deletion = postDeletion(post);
        if (deletion !== null) deleted.set(reference, deletion);
        if (post.edited_at !== undefined) edited.add(reference);
      }
    }
  }
  return readings.size === 0
    ? NOTHING_PUBLISHED
    : { ...NOTHING_PUBLISHED, deleted, edited, readings };
}

export function usePublishTreeNames(issueKey: string, nodes: readonly ConversationNode[]): void {
  usePublishReferenceNames(useMemo(() => treeReferenceNames(issueKey, nodes), [issueKey, nodes]));
}
