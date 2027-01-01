import { useEffect } from "react";

import { composerNameOf } from "../conversation/composer-names";
import type { UnsentDrafts } from "../conversation/unsent-drafts";
import { useUnsentDrafts } from "../conversation/unsent-drafts";
import { INBOX_THREAD_SEND } from "../inbox/inbox-row";
import { replyDraft, setReplyDraft } from "../inbox/reply-drafts";
import { COMMENT_EDIT_SEND_KEY } from "./comment-edit";

type ThreadKind = "ask" | "comment" | "message";

const OLD_REPLY_FAMILY: Record<ThreadKind, string> = {
  ask: "threads-reply",
  comment: "threads-reply",
  message: "threads-message",
};

const OLD_COMMENT_EDIT = "threads-comment-edit";

function newBoxOf(
  kind: ThreadKind,
  threadId: string,
  unsent: UnsentDrafts
): { readonly read: () => string; readonly write: (body: string) => void } {
  if (kind === "ask") {
    return {
      read: () => replyDraft(threadId),
      write: (body) => setReplyDraft(threadId, { text: body, writtenSettled: true }),
    };
  }
  const name = composerNameOf([INBOX_THREAD_SEND, threadId]);
  return {
    read: () => unsent.read(name)?.body ?? "",
    write: (body) => unsent.write(name, { body, replacement: "" }),
  };
}

export function useOldThreadDrafts(
  kind: ThreadKind,
  threadId: string,
  posts: readonly string[] | undefined
): void {
  const unsent = useUnsentDrafts();
  const postsKey = posts?.join(" ");
  useEffect(() => {
    if (postsKey === undefined) return;
    const ids = postsKey.split(" ");
    const family = OLD_REPLY_FAMILY[kind];
    const kept = ids
      .flatMap((record) => [...ids, "foot"].map((post) => composerNameOf([family, record, post])))
      .flatMap((name) => {
        const body = unsent.read(name)?.body ?? "";
        return body.trim() === "" ? [] : [{ body, name }];
      });
    const box = newBoxOf(kind, threadId, unsent);
    if (kept.length > 0 && box.read() === "") {
      const body = kept.map((one) => one.body).join("\n\n");
      box.write(body);
      if (box.read() === body) {
        for (const one of kept) unsent.write(one.name, undefined);
      }
    }
    for (const id of ids) {
      const from = composerNameOf([OLD_COMMENT_EDIT, id]);
      const draft = unsent.read(from);
      const to = composerNameOf([...COMMENT_EDIT_SEND_KEY, id]);
      if (draft === undefined || unsent.read(to) !== undefined) continue;
      unsent.write(to, draft);
      if (unsent.read(to)?.body === draft.body) unsent.write(from, undefined);
    }
  }, [kind, postsKey, threadId, unsent]);
}
