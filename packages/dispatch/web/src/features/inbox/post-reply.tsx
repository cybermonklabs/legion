import type { CommentWithTrees } from "@legion/contracts";
import { Button, CONTROL_ROW, PaletteScope } from "@legion/design/ui";
import { createContext, type ReactNode, useContext, useEffect, useMemo, useState } from "react";

import { usePageWords } from "../../components/tooltips";
import { inputMethodKey } from "../../hooks/inputMethodKey";
import { postDeletion } from "../refs/post-marks";

interface PostReply {
  readonly back: () => void;
  readonly choose: (id: string) => void;
  readonly chrome: Readonly<Record<string, string>>;
  readonly post: CommentWithTrees | undefined;
  readonly word: string;
}

interface Chosen {
  readonly post: string;
  readonly thread: string;
}

export const PostReplyContext = createContext<PostReply | null>(null);

export function usePostReply(
  threadId: string,
  posts: readonly CommentWithTrees[]
): PostReply | null {
  const page = usePageWords();
  const [chosen, setChosen] = useState<Chosen>();
  const post =
    chosen?.thread === threadId
      ? posts.find((one) => one.id === chosen.post && postDeletion(one) === null)
      : undefined;
  return useMemo(
    () =>
      page === null
        ? null
        : {
            back: () => setChosen(undefined),
            choose: (id: string) =>
              setChosen(id === post?.id ? undefined : { post: id, thread: threadId }),
            chrome: page.pageChrome,
            post,
            word: page.CONTROL_LABELS.reply,
          },
    [page, post, threadId]
  );
}

export function PostReplyLine({
  className,
  id,
}: {
  readonly className: string;
  readonly id: string;
}): ReactNode {
  const reply = useContext(PostReplyContext);
  if (reply === null) return null;
  return (
    <PaletteScope name="page">
      <p className={`${CONTROL_ROW} ${className}`}>
        <Button
          data-entry-reply={id}
          onClick={() => reply.choose(id)}
          variant="link"
          {...reply.chrome}
        >
          {reply.word}
        </Button>
      </p>
    </PaletteScope>
  );
}

export function PostReplyBox<Root>({
  children,
  root,
}: {
  readonly children: (parent: CommentWithTrees | Root) => ReactNode;
  readonly root: Root;
}): ReactNode {
  const reply = useContext(PostReplyContext);
  const [box, setBox] = useState<HTMLDivElement | null>(null);
  const back = reply?.post === undefined ? undefined : reply.back;
  useEffect(() => {
    if (box === null || back === undefined) return;
    const heard = (event: KeyboardEvent) => {
      if (event.key !== "Escape" || event.defaultPrevented || inputMethodKey(event)) return;
      if (!(event.target instanceof Node) || !box.contains(event.target)) return;
      event.preventDefault();
      back();
    };
    document.addEventListener("keydown", heard);
    return () => document.removeEventListener("keydown", heard);
  }, [back, box]);
  if (reply === null) return children(root);
  return (
    <div className="contents" ref={setBox}>
      {children(reply.post ?? root)}
    </div>
  );
}
