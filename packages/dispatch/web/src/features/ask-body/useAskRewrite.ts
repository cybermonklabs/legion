import { notifyManager, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ComponentProps, useLayoutEffect, useState } from "react";

import type { WriteBounds } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import type { Ask, AskRewriteAnswer, TextRewrite, TextWording } from "../../api/types";
import { armAcceptedPress, armHeldControl } from "../../components/focus-place";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { compareTimestamps } from "../../lib/timestamps";
import { newerRewrite, originalWording } from "../inbox/ask-rewrite";
import type { AskPress } from "../inbox/ask-writes";
import { ownerReadKeys } from "../inbox/owner-reads";
import type { RewriteBadge } from "../inbox/RewriteBadge";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { useBlockDraws } from "./block-question";
import { useDraftReveal } from "./useDraftReveal";

interface RewritePress extends AskPress {
  readonly questionWords: string;
  readonly instructions?: string;
}

export interface RewriteInstructions {
  readonly close: () => void;
  readonly running: boolean;
  readonly selectAll: boolean;
  readonly send: (instructions: string) => void;
  readonly setText: (text: string) => void;
  readonly text: string;
}

interface HeldBox {
  readonly askId: string;
  readonly open: boolean;
  readonly selectAll: boolean;
  readonly text: string;
}

function closedBox(askId: string): HeldBox {
  return { askId, open: false, selectAll: false, text: "" };
}

function startedRunKey(askId: string): readonly [string, string] {
  return ["ask-rewrite-started-run", askId];
}

export interface AskRewrite {
  readonly badge: ComponentProps<typeof RewriteBadge>;
  readonly blockText: HTMLElement | null;
  readonly blockReady: boolean;
  readonly handBack: () => void;
  readonly run: string;
  readonly draft: string | undefined;
  readonly instructions: RewriteInstructions | undefined;
  readonly original: TextWording | undefined;
  readonly revealing: boolean;
  readonly running: boolean;
  readonly start: (keyTarget?: Element | null) => void;
  readonly startWithInstructions: (keyTarget?: Element | null) => void;
  readonly toggleOriginal: (() => void) | undefined;
}

export function useAskRewrite({
  ask,
  questionSlot,
  inBlock,
  isApproval,
  questionLabel,
  rewrite,
  root,
}: {
  ask: Ask;
  questionSlot: HTMLElement | null;
  inBlock: boolean;
  isApproval: boolean;
  questionLabel: () => string;
  rewrite: (id: string, bounds: WriteBounds, instructions?: string) => Promise<AskRewriteAnswer>;
  root: Element | null;
}): AskRewrite {
  const queryClient = useQueryClient();
  const [showingOriginal, setShowingOriginal] = useState(false);
  const [handedBack, setHandedBack] = useState<string>();
  const [press, setPress] = useState<(ModelAidPress & { readonly askId: string }) | undefined>();
  const readAgain = (rewritten: Ask): Promise<void> =>
    Promise.all(
      [...ownerReadKeys(rewritten), ["ask-thread", rewritten.id]].map((queryKey) =>
        queryClient.invalidateQueries({ queryKey })
      )
    ).then(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      notifyManager.schedule(resolve);
      return promise;
    });
  const [box, setBox] = useState<HeldBox>(() => closedBox(ask.id));
  const heldBox = box.askId === ask.id ? box : closedBox(ask.id);
  const changeBox = (change: (held: HeldBox) => HeldBox) =>
    setBox((held) => change(held.askId === ask.id ? held : closedBox(ask.id)));
  const rewriting = useKeyedWrite({
    inline: true,
    label: (press: RewritePress) => `Rewrite of “${press.questionWords}”`,
    method: "POST",
    write: (press: RewritePress, bounds) => rewrite(press.ask.id, bounds, press.instructions),
    onSuccess: (answer, press) => {
      if (answer?.started) {
        queryClient.setQueryData(startedRunKey(press.ask.id), answer.rewrite.at);
      }
      if (
        answer !== null &&
        !answer.started &&
        press.instructions !== undefined &&
        answer.rewrite.instructions !== press.instructions
      ) {
        setBox({ askId: press.ask.id, open: true, selectAll: false, text: press.instructions });
      }
    },
    onSettled: (_answer, _error, press) => {
      void readAgain(press.ask);
    },
  });
  const rewriteOfShown = rewriting.variables?.ask.id === ask.id;
  const rewritePending = rewriteOfShown && rewriting.isPending;
  const pressInstructions = rewriteOfShown ? rewriting.variables?.instructions : undefined;
  const pressRewrite: TextRewrite | undefined = !rewriteOfShown
    ? undefined
    : rewriting.isError
      ? {
          at: new Date(rewriting.submittedAt).toISOString(),
          by: "person",
          ...(pressInstructions === undefined ? {} : { instructions: pressInstructions }),
          original: { body: ask.question },
          reason: rewriting.error.message,
          state: "failed",
        }
      : (rewriting.data?.rewrite ?? undefined);
  const shownRewrite = newerRewrite(pressRewrite, ask.rewrite);
  const rewriteRunning = rewritePending || shownRewrite?.state === "rewriting";
  const original = originalWording(shownRewrite, showingOriginal);
  const startedRun = useQuery({
    enabled: false,
    queryFn: () => null,
    queryKey: startedRunKey(ask.id),
  }).data;
  const isOpen = ask.state === "open";
  const draftPath =
    isOpen &&
    !rewritePending &&
    shownRewrite?.state === "rewriting" &&
    typeof startedRun === "string" &&
    compareTimestamps(shownRewrite.at, startedRun) === 0
      ? `/api/v1/asks/${ask.id}/rewrites/stream`
      : null;
  const stream = useModelDraft<{ readonly body: string } | null>(
    draftPath,
    () => readAgain(ask),
    shownRewrite?.at
  );
  const started = typeof startedRun === "string" ? startedRun : undefined;
  const run = `${ask.id}:${rewritePending ? `press:${rewriting.submittedAt}` : (started ?? "")}`;
  const blockFrame = questionSlot?.parentElement ?? null;
  const failed = shownRewrite?.state === "failed";
  const settled =
    !rewriteRunning && !showingOriginal && (shownRewrite?.state === "rewritten" || failed)
      ? ask.question
      : undefined;
  const savedRun =
    shownRewrite?.state === "rewritten" &&
    ask.rewrite?.state === "rewritten" &&
    compareTimestamps(ask.rewrite.at, shownRewrite.at) === 0;
  const editorWording = failed || savedRun ? settled : undefined;
  const blockReady = useBlockDraws(blockFrame, editorWording);
  const blockMode = !inBlock
    ? undefined
    : !isOpen ||
        showingOriginal ||
        handedBack === run ||
        stream === null ||
        (rewriteRunning && stream === undefined)
      ? "release"
      : blockFrame === null
        ? "stream"
        : "hold";
  const reveal = useDraftReveal(stream?.body || undefined, settled, run, blockMode);
  const draft = reveal.markdown;
  const ownWordsInBlock = isOpen && (original !== undefined || draft !== undefined);
  useLayoutEffect(() => {
    if (!ownWordsInBlock || !blockFrame || !questionSlot?.isConnected) return undefined;
    blockFrame.setAttribute("data-ask-original", "");
    const unhide = () => blockFrame.removeAttribute("data-ask-original");
    const watch = new MutationObserver(() => {
      if (questionSlot.parentElement !== blockFrame) unhide();
    });
    watch.observe(blockFrame, { childList: true });
    return () => {
      watch.disconnect();
      unhide();
    };
  }, [blockFrame, ownWordsInBlock, questionSlot]);
  const runs = isOpen && !isApproval && !rewriteRunning;
  const armKeyTarget = (keyTarget: Element | null | undefined, arm: (control: Element) => void) => {
    if (keyTarget != null && root?.contains(keyTarget) === true) arm(keyTarget);
  };
  const send = (instructions?: string, keyTarget?: Element | null) => {
    if (!runs) return;
    armKeyTarget(keyTarget, armAcceptedPress);
    setShowingOriginal(false);
    setBox(closedBox(ask.id));
    setPress({ askId: ask.id, at: performance.now(), instructions: instructions !== undefined });
    rewriting.mutate({
      ask,
      questionWords: questionLabel(),
      ...(instructions === undefined ? {} : { instructions }),
    });
  };
  const failedInstructions =
    shownRewrite?.state === "failed" ? shownRewrite.instructions : undefined;
  const openBox = (keyTarget?: Element | null) => {
    if (!runs) return;
    armKeyTarget(keyTarget, armHeldControl);
    changeBox((held) =>
      failedInstructions === undefined
        ? { ...held, open: true, selectAll: false }
        : { ...held, open: true, selectAll: true, text: failedInstructions }
    );
  };
  useModelAidMark(
    "rewrite",
    press?.askId === ask.id ? press : undefined,
    rewriteRunning || reveal.revealing
      ? draft === undefined
        ? "running"
        : "draft"
      : shownRewrite?.state === "rewritten"
        ? "words"
        : shownRewrite?.state === "failed"
          ? "failure"
          : "idle"
  );
  const toggleOriginal = () => {
    if (inBlock) setHandedBack(run);
    setShowingOriginal((shown) => !shown);
  };
  return {
    badge: {
      onRetry: isOpen
        ? failedInstructions === undefined
          ? () => send()
          : () => openBox()
        : undefined,
      onToggle: toggleOriginal,
      rewrite: shownRewrite,
      running: rewritePending,
      showingOriginal: original !== undefined,
      toggleKey: "w",
    },
    blockText: blockFrame?.querySelector<HTMLElement>(":scope > [data-proof-block-content]") ?? null,
    blockReady: editorWording !== undefined && blockReady,
    handBack: () => setHandedBack(run),
    run,
    draft,
    instructions:
      heldBox.open && isOpen && !isApproval
        ? {
            close: () => changeBox((held) => ({ ...held, open: false })),
            running: rewriteRunning,
            selectAll: heldBox.selectAll,
            send,
            setText: (text) => changeBox((held) => ({ ...held, selectAll: false, text })),
            text: heldBox.text,
          }
        : undefined,
    original,
    revealing: reveal.revealing,
    running: rewriteRunning,
    start: (keyTarget) => send(undefined, keyTarget),
    startWithInstructions: openBox,
    toggleOriginal: shownRewrite?.state === "rewritten" ? toggleOriginal : undefined,
  };
}
