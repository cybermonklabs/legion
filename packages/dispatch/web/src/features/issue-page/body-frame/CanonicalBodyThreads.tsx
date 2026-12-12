import { useQuery } from "@tanstack/react-query";
import { type ReactNode, useLayoutEffect, useMemo, useRef, useState } from "react";
import { createPortal } from "react-dom";

import { api } from "../../../api/client";
import { whoAmIQuery } from "../../../api/queries";
import type { IssueDetails } from "../../../api/types";
import type { SaveCommentEdit } from "../../conversation/send-request";
import { useCommentActionQueue } from "../../margin/useCommentActionQueue";
import { EVENT_FRESH } from "../../refs/reference-target";
import { useKeyedWrite } from "../../writes/useKeyedWrite";
import { usePageOutline } from "../outline/CanonicalOutlineProvider";
import type { OutlineNode, OutlinePlacement } from "../outline/outline-source";
import { TEXT_COMMENT_ANSWERS, TEXT_THREAD_WORDS } from "../page-words";
import { useBodyFrame } from "./BodyFrame";
import { type MarginThreadCardProps, type MarginThreadEntry, MarginThreads } from "./MarginThreads";
import {
  TextCommentComposer,
  type TextCommentSend,
  type TextCommentSendAnswer,
  useTextCommentComposerState,
} from "./TextCommentComposer";
import {
  canonicalTextCommentThreads,
  placeTextCommentThreads,
  type TextCommentTarget,
} from "./text-comments";

interface TextSurface {
  readonly node: OutlineNode;
  readonly row: HTMLElement;
  readonly words: HTMLElement;
  readonly host: HTMLElement;
  readonly top: number;
}

const TEXT_SURFACE = "[data-node-row], [data-memo-surface], [data-canonical-text-surface]";

/** Every live canonical view shares this adapter. The DOM supplies only drawn placements and
 * rectangles; identities, words, anchors and membership always come from the shared answer.
 * Portals put inline threads after a node's facts, before the host's following child rows. */
export function CanonicalBodyThreads({
  children,
  issue,
}: {
  readonly children: ReactNode;
  readonly issue: IssueDetails;
}): ReactNode {
  const outline = usePageOutline()?.outline;
  const source = outline?.source;
  const frame = useBodyFrame();
  const main = useRef<HTMLDivElement>(null);
  const [surfaces, setSurfaces] = useState<readonly TextSurface[]>([]);
  const [composerHost, setComposerHost] = useState<HTMLDivElement | null>(null);
  const [focusedThread, setFocusedThread] = useState<string>();
  const [editingCommentId, setEditingCommentId] = useState<string>();
  const [savingCommentEditId, setSavingCommentEditId] = useState<string>();
  const writing = useTextCommentComposerState().selection !== undefined;
  const reader = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login ?? "";
  const owner = useMemo(() => ({ key: issue.key, kind: "issue" as const }), [issue.key]);
  const actions = useCommentActionQueue({
    issue: issue.key,
    onSuccess: () => void outline?.invalidate(),
  });
  useLayoutEffect(() => {
    const element = main.current;
    if (element === null || source === undefined) {
      setSurfaces((held) => (held.length === 0 ? held : []));
      return;
    }
    const measure = () => {
      const top = element.getBoundingClientRect().top;
      const next: TextSurface[] = [];
      for (const row of element.querySelectorAll<HTMLElement>(TEXT_SURFACE)) {
        if (row.closest("[data-margin-item]") !== null) continue;
        const node = source.nodes.get(row.dataset.nodeId ?? "");
        const words = row.querySelector<HTMLElement>("[data-node-words]");
        const host = words?.parentElement;
        if (node === undefined || words == null || host == null) continue;
        if (words.closest(TEXT_SURFACE) !== row) continue;
        next.push({ host, node, row, top: row.getBoundingClientRect().top - top, words });
      }
      setSurfaces((held) =>
        held.length === next.length &&
        held.every((surface, index) => {
          const other = next[index];
          return (
            surface.row === other?.row &&
            surface.node === other.node &&
            surface.words === other.words &&
            surface.top === other.top
          );
        })
          ? held
          : next
      );
    };
    measure();
    const mutations = new MutationObserver(measure);
    mutations.observe(element, { childList: true, subtree: true });
    const resize = new ResizeObserver(measure);
    resize.observe(element);
    return () => {
      mutations.disconnect();
      resize.disconnect();
    };
  }, [source]);
  const canonicalThreads = useMemo(
    () => (source === undefined ? [] : canonicalTextCommentThreads(source)),
    [source]
  );
  const threads = useMemo((): readonly MarginThreadEntry[] => {
    if (source === undefined) return [];
    const drawn: OutlinePlacement[] = surfaces.map(({ node, row }) => ({
      node,
      nodeId: node.id,
      parentId: row.dataset.parentId ?? node.parent?.id ?? null,
      placementKey: JSON.stringify([row.dataset.parentId ?? node.parent?.id ?? null, node.id]),
    }));
    return placeTextCommentThreads(source, canonicalThreads, drawn).flatMap((entry) => {
      const surface = surfaces.find(
        (held) =>
          held.node.id === entry.placement.nodeId &&
          (held.row.dataset.parentId ?? held.node.parent?.id ?? null) === entry.placement.parentId
      );
      return surface === undefined
        ? []
        : [
            {
              ...entry,
              nodeElement: surface.row,
              nodeTop: surface.top,
              parentId: entry.placement.parentId,
              quoteElement: surface.words,
              quoteTop: surface.top,
            },
          ];
    });
  }, [canonicalThreads, source, surfaces]);
  const edit: SaveCommentEdit = async (id, save) => {
    setSavingCommentEditId(id);
    try {
      const answer = await save();
      setEditingCommentId(undefined);
      await outline?.invalidate();
      return answer;
    } finally {
      setSavingCommentEditId(undefined);
    }
  };
  const cardProps = (entry: MarginThreadEntry): MarginThreadCardProps => ({
    actionFailure: actions.actionFailure,
    artifactSlug: undefined,
    editingCommentId,
    hovered: false,
    isClosed: issue.closed_at !== null,
    onAction: (id, kind) => actions.mutateItem({ id, kind }),
    onEdit: edit,
    onEditingChange: setEditingCommentId,
    onRetryAction: actions.retryItem,
    onToggle: () => setFocusedThread(entry.thread.key),
    owner,
    pendingAction: actions.pendingActionIds.has(entry.thread.key),
    savingCommentEditId,
    viewerLogin: reader,
  });
  const hasMargin = frame.margin === "side" && (threads.length > 0 || writing);
  return (
    <div
      className={hasMargin ? "grid min-w-0 grid-cols-[minmax(0,1fr)_280px] gap-x-6" : "min-w-0"}
      data-canonical-text-threads=""
    >
      <div className="min-w-0" ref={main}>
        {children}
        {surfaces.map((surface, index) =>
          createPortal(
            <div className="col-span-full min-w-0" data-canonical-node-threads="">
              <CanonicalTextComposer
                composerHost={frame.margin === "side" ? composerHost : null}
                isClosed={issue.closed_at !== null}
                issueKey={issue.key}
                node={surface.node}
                onSent={() => void outline?.invalidate()}
                words={surface.words}
              />
              <MarginThreads
                cardProps={cardProps}
                focusedThreadId={focusedThread}
                mode="inline"
                onFocusThread={setFocusedThread}
                threads={threads.filter((entry) => entry.nodeElement === surface.row)}
              />
            </div>,
            surface.host,
            `${surface.node.id}:${index}`
          )
        )}
      </div>
      <MarginThreads
        cardProps={cardProps}
        composer={writing ? <div ref={setComposerHost} /> : null}
        focusedThreadId={focusedThread}
        mode="side"
        onFocusThread={setFocusedThread}
        threads={threads}
      />
    </div>
  );
}

interface TextSendResult {
  readonly id: string;
  readonly quoteKept: boolean;
}

function CanonicalTextComposer({
  composerHost,
  isClosed,
  issueKey,
  node,
  onSent,
  words,
}: {
  readonly composerHost: HTMLElement | null;
  readonly isClosed: boolean;
  readonly issueKey: string;
  readonly node: OutlineNode;
  readonly onSent: () => void;
  readonly words: HTMLElement;
}): ReactNode {
  const wordsRef = useMemo(() => ({ current: words }), [words]);
  const document = node.document as { readonly artifact_id?: string } | undefined;
  // No native node-comment transport is built yet. Only served document and reply anchors
  // bind a writing box; a paragraph's id is never reconstructed from its words.
  const target = useMemo(() => {
    if (typeof document?.artifact_id === "string" && typeof node.block_id === "string") {
      const served: TextCommentTarget = {
        artifactId: document.artifact_id,
        blockId: node.block_id,
        kind: "document",
      };
      return served;
    }
    if (
      (node.kind !== "ask" && node.kind !== "comment" && node.kind !== "message") ||
      node.text_tree === undefined
    ) {
      return undefined;
    }
    const parentKind = node.kind;
    return (range: Range): TextCommentTarget | undefined => {
      const element =
        range.startContainer instanceof Element
          ? range.startContainer
          : range.startContainer.parentElement;
      const block = element?.closest<HTMLElement>("[data-block-id]");
      const blockId = block?.dataset.blockId;
      return blockId !== undefined &&
        block !== null &&
        block !== undefined &&
        words.contains(block) &&
        block.contains(range.endContainer)
        ? { blockId, kind: "reply", parentId: node.id, parentKind }
        : undefined;
    };
  }, [document?.artifact_id, node.block_id, node.id, node.kind, node.text_tree, words]);
  const write = useKeyedWrite<TextSendResult, TextCommentSend>({
    inline: true,
    issue: issueKey,
    label: () => TEXT_THREAD_WORDS.comment,
    method: "POST",
    onSuccess: onSent,
    write: async ({ body, selection }, bounds) => {
      const destination = selection.target;
      if (destination.kind === "node") throw new Error(TEXT_COMMENT_ANSWERS.unbound);
      if (destination.kind === "reply" && destination.parentKind === "message") {
        const answer = await api.createMessage(
          issueKey,
          {
            body,
            in_reply_to: destination.parentId,
            in_reply_to_block: destination.blockId,
            quote: selection.quote,
          },
          bounds
        );
        return { id: answer.id, quoteKept: answer.reply_block !== null };
      }
      const answer = await api.createComment(
        issueKey,
        destination.kind === "document"
          ? { anchor: { artifact: destination.artifactId, quote: selection.quote }, body }
          : {
              body,
              ...(destination.parentKind === "ask"
                ? { ask_id: destination.parentId }
                : { reply_to: destination.parentId }),
              quote: selection.quote,
              reply_to_block: destination.blockId,
            },
        bounds
      );
      return { id: answer.id, quoteKept: answer.anchor !== null || answer.reply_block !== null };
    },
  });
  const send = async (input: TextCommentSend): Promise<TextCommentSendAnswer> => {
    if (input.kind !== "comment") {
      return { kind: "refused", reason: TEXT_COMMENT_ANSWERS.unbound };
    }
    const answer = await write.mutateAsync(input);
    return {
      id: answer?.id,
      kind: "accepted",
      quoteKept: answer?.quoteKept ?? true,
    };
  };
  return (
    <TextCommentComposer
      composerHost={composerHost}
      node={node}
      onSend={send}
      quoteRevision={typeof node.edited_at === "string" ? node.edited_at : node.text}
      readiness={{ anchorReady: target !== undefined, composerAvailable: !isClosed }}
      readOnly
      target={target}
      wordsRef={wordsRef}
    />
  );
}
