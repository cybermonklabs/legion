import type { ReactNode } from "react";

import type { DisplayTree } from "../../api/types";
import { actorLabelText } from "../refs/AgentName";
import { type DeletablePost, deletedLineText, postDeletion } from "../refs/post-marks";
import type { Conversation } from "./conversation-model";

const BLOCK_END: Record<string, true> = {
  paragraph: true,
  heading: true,
  codeBlock: true,
  listItem: true,
  taskItem: true,
  tableCell: true,
  tableHeader: true,
  tableRow: true,
};

function collectTreeText(value: unknown, parts: string[]): void {
  if (typeof value !== "object" || value === null) return;
  const node = value as {
    type?: string;
    text?: unknown;
    content?: unknown;
    attrs?: { alt?: unknown };
  };
  if (typeof node.text === "string") parts.push(node.text);
  if (node.type === "image" && typeof node.attrs?.alt === "string") parts.push(node.attrs.alt);
  if (Array.isArray(node.content)) {
    for (const child of node.content) collectTreeText(child, parts);
  }
  if (
    node.type === "hardBreak" ||
    (node.type !== undefined && Object.hasOwn(BLOCK_END, node.type))
  ) {
    parts.push("\n");
  }
}

function loadedText(markdown: string, tree: DisplayTree | null | undefined): string {
  if (tree == null) return markdown;
  const parts: string[] = [];
  collectTreeText(tree, parts);
  return parts.join("").trimEnd();
}

function postText(post: DeletablePost & { body: string; body_tree?: DisplayTree | null }): string {
  const deleted = postDeletion(post);
  return deleted === null
    ? loadedText(post.body, post.body_tree)
    : deletedLineText(deleted, { label: actorLabelText });
}

interface Passage {
  readonly id: string;
  readonly author: string;
  readonly text: string;
}

function passages(item: Conversation): readonly Passage[] {
  switch (item.kind) {
    case "comment":
      return [{ id: item.id, author: actorLabelText(item.root.author), text: postText(item.root) }];
    case "message":
    case "targeted-message":
      return [item.root, ...item.replies].map((post) => ({
        id: post.id,
        author: actorLabelText(post.author),
        text: postText(post),
      }));
    case "handoff":
      return [
        {
          id: item.id,
          author: actorLabelText(item.handoff.author),
          text: `${item.handoff.phase} handoff, version ${item.handoff.version}`,
        },
      ];
    case "ask": {
      const ask = item.ask;
      const question = loadedText(ask.question, ask.question_tree);
      const choices = (ask.options ?? []).flatMap((option) =>
        option.description === undefined
          ? [loadedText(option.label, option.label_tree)]
          : [
              loadedText(option.label, option.label_tree),
              loadedText(option.description, option.description_tree),
            ]
      );
      const shown: Passage[] = [
        {
          id: item.id,
          author: actorLabelText(ask.author),
          text: [question, ...choices].join("\n"),
        },
      ];
      const answer = ask.state === "answered" ? ask.answer : null;
      if (answer !== null && answer !== undefined) {
        shown.push({
          id: `${item.id}:answer`,
          author: actorLabelText({ kind: "user", id: answer.user, act: answer.act }),
          text: [...(answer.selected ?? []), loadedText(answer.text ?? "", answer.text_tree)].join(
            "\n"
          ),
        });
      }
      if (ask.resolution != null) {
        shown.push({
          id: `${item.id}:resolution`,
          author: actorLabelText(ask.resolution.actor),
          text: ask.resolution.reason,
        });
      }
      return shown;
    }
  }
}

export function StaticConversationTurn({ item }: { readonly item: Conversation }): ReactNode {
  return (
    <li
      className="my-2 min-h-24 break-words rounded-lg px-2 py-1"
      data-turn={item.id}
      data-turn-deferred=""
    >
      {passages(item).map(({ id, author, text }) => (
        <div key={id}>
          <p className="text-sm font-medium">{author}</p>
          <p className="whitespace-pre-wrap">{text}</p>
        </div>
      ))}
    </li>
  );
}
