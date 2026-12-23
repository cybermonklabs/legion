import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { type ComponentProps, useLayoutEffect, useState } from "react";

import type { WriteBounds } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import type { Ask, AskRewriteAnswer, TextRewrite, TextWording } from "../../api/types";
import { armHeldControl } from "../../components/focus-place";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { compareTimestamps } from "../../lib/timestamps";
import { newerRewrite, originalWording } from "../inbox/ask-rewrite";
import type { AskPress } from "../inbox/ask-writes";
import { ownerReadKeys } from "../inbox/owner-reads";
import type { RewriteBadge } from "../inbox/RewriteBadge";
import { useKeyedWrite } from "../writes/useKeyedWrite";

interface RewritePress extends AskPress {
  readonly questionWords: string;
}

export interface AskRewrite {
  readonly badge: ComponentProps<typeof RewriteBadge>;
  readonly draft: string | undefined;
  readonly original: TextWording | undefined;
  readonly running: boolean;
  /** The reader's Rewrite, which the card's menu and its `r` press. It sends nothing for an ask
   *  that is not open, for an approval request, and while a rewrite runs. `r` passes the control
   *  it acted from (`keyTarget`); the menu's item and the badge's own press pass none. */
  readonly start: (keyTarget?: Element | null) => void;
  readonly toggleOriginal: (() => void) | undefined;
}

export function useAskRewrite({
  ask,
  inBlock,
  isApproval,
  questionLabel,
  rewrite,
  root,
}: {
  ask: Ask;
  inBlock: boolean;
  isApproval: boolean;
  questionLabel: () => string;
  rewrite: (id: string, bounds: WriteBounds) => Promise<AskRewriteAnswer>;
  root: Element | null;
}): AskRewrite {
  const queryClient = useQueryClient();
  const [showingOriginal, setShowingOriginal] = useState(false);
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
  const rewriting = useKeyedWrite({
    inline: true,
    label: (press: RewritePress) => `Rewrite of “${press.questionWords}”`,
    method: "POST",
    write: (press: RewritePress, bounds) => rewrite(press.ask.id, bounds),
    onSettled: (_answer, _error, press) => {
      void readAgain(press.ask);
    },
  });
  const rewriteOfShown = rewriting.variables?.ask.id === ask.id;
  const rewritePending = rewriteOfShown && rewriting.isPending;
  const pressRewrite: TextRewrite | undefined = !rewriteOfShown
    ? undefined
    : rewriting.isError
      ? {
          at: new Date(rewriting.submittedAt).toISOString(),
          by: "person",
          original: { body: ask.question },
          reason: rewriting.error.message,
          state: "failed",
        }
      : (rewriting.data?.rewrite ?? undefined);
  const shownRewrite = newerRewrite(pressRewrite, ask.rewrite);
  const rewriteRunning = rewritePending || shownRewrite?.state === "rewriting";
  const original = originalWording(shownRewrite, showingOriginal);
  const pressRun =
    rewriteOfShown && rewriting.data?.started === true ? rewriting.data.rewrite : undefined;
  const draftPath =
    pressRun !== undefined &&
    shownRewrite?.state === "rewriting" &&
    compareTimestamps(shownRewrite.at, pressRun.at) === 0
      ? `/api/v1/asks/${ask.id}/rewrites/stream`
      : null;
  const draft =
    useModelDraft<{ readonly body: string } | null>(draftPath, () => readAgain(ask))?.body ||
    undefined;
  const ownWordsInBlock = inBlock && (original !== undefined || draft !== undefined);
  useLayoutEffect(() => {
    const frameElement = root?.closest('[data-proof-block-type="ask"]');
    if (!ownWordsInBlock || frameElement == null) return undefined;
    frameElement.setAttribute("data-ask-original", "");
    return () => frameElement.removeAttribute("data-ask-original");
  }, [root, ownWordsInBlock]);
  const isOpen = ask.state === "open";
  const startRewrite = (keyTarget: Element | null = null) => {
    if (!isOpen || isApproval || rewriteRunning) return;
    // A key presses no control, so it arms none of the hand-offs a press arms, and the press
    // draws Rewriting… in the badge's place at once. So the control `r` acted from is armed here,
    // as the badge's own press arms itself (`heldPress`): when that control is the badge, the
    // focus goes on to a control that stays rather than to the page body.
    if (keyTarget !== null && root?.contains(keyTarget) === true) armHeldControl(keyTarget);
    setShowingOriginal(false);
    setPress({ askId: ask.id, at: performance.now() });
    rewriting.mutate({ ask, questionWords: questionLabel() });
  };
  useModelAidMark(
    "rewrite",
    press?.askId === ask.id ? press : undefined,
    rewriteRunning
      ? draft === undefined
        ? "running"
        : "draft"
      : shownRewrite?.state === "rewritten"
        ? "words"
        : shownRewrite?.state === "failed"
          ? "failure"
          : "idle"
  );
  const toggleOriginal = () => setShowingOriginal((shown) => !shown);
  return {
    badge: {
      onRetry: isOpen ? startRewrite : undefined,
      onToggle: toggleOriginal,
      rewrite: shownRewrite,
      running: rewritePending,
      showingOriginal: original !== undefined,
      toggleKey: "w",
    },
    draft,
    original,
    running: rewriteRunning,
    start: startRewrite,
    toggleOriginal: shownRewrite?.state === "rewritten" ? toggleOriginal : undefined,
  };
}
