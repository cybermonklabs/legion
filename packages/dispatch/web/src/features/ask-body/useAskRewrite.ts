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
  readonly instructions?: string;
}

/** The box a Rewrite's instructions are typed in (`RewriteInstructionsBox`), while it is open:
 *  what its field holds, whether that text opens selected, whether a run holds the ask, and its
 *  acts. */
export interface RewriteInstructions {
  readonly close: () => void;
  readonly running: boolean;
  readonly selectAll: boolean;
  readonly send: (instructions: string) => void;
  readonly setText: (text: string) => void;
  readonly text: string;
}

/** What the box holds for the ask `askId` while the card draws it: whether it is open, its text,
 *  and whether that text opens selected. */
interface HeldBox {
  readonly askId: string;
  readonly open: boolean;
  readonly selectAll: boolean;
  readonly text: string;
}

/** The box of the ask `askId` as the card first draws it: closed, and empty. */
function closedBox(askId: string): HeldBox {
  return { askId, open: false, selectAll: false, text: "" };
}

export interface AskRewrite {
  readonly badge: ComponentProps<typeof RewriteBadge>;
  readonly draft: string | undefined;
  readonly instructions: RewriteInstructions | undefined;
  readonly original: TextWording | undefined;
  readonly running: boolean;
  readonly start: (keyTarget?: Element | null) => void;
  readonly startWithInstructions: (keyTarget?: Element | null) => void;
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
  rewrite: (id: string, bounds: WriteBounds, instructions?: string) => Promise<AskRewriteAnswer>;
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
  const [box, setBox] = useState<HeldBox>(() => closedBox(ask.id));
  // The box is the ask's: a host that draws one card for one ask after another draws the next
  // ask's box closed and empty.
  const heldBox = box.askId === ask.id ? box : closedBox(ask.id);
  const changeBox = (change: (held: HeldBox) => HeldBox) =>
    setBox((held) => change(held.askId === ask.id ? held : closedBox(ask.id)));
  const rewriting = useKeyedWrite({
    inline: true,
    label: (press: RewritePress) => `Rewrite of “${press.questionWords}”`,
    method: "POST",
    write: (press: RewritePress, bounds) => rewrite(press.ask.id, bounds, press.instructions),
    // A press that found another run holding the ask started none, and that run follows other
    // instructions or none: the box opens again with the person's own, which the box says it holds
    // back while that run runs.
    onSuccess: (answer, press) => {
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
  const runs = isOpen && !isApproval && !rewriteRunning;
  const armKeyTarget = (keyTarget: Element | null | undefined) => {
    if (keyTarget != null && root?.contains(keyTarget) === true) armHeldControl(keyTarget);
  };
  const send = (instructions?: string, keyTarget?: Element | null) => {
    if (!runs) return;
    armKeyTarget(keyTarget);
    setShowingOriginal(false);
    setBox(closedBox(ask.id));
    setPress({ askId: ask.id, at: performance.now(), instructions: instructions !== undefined });
    rewriting.mutate({
      ask,
      questionWords: questionLabel(),
      ...(instructions === undefined ? {} : { instructions }),
    });
  };
  // A failed run's instructions, which its badge and `Shift+R` offer back to change.
  const failedInstructions =
    shownRewrite?.state === "failed" ? shownRewrite.instructions : undefined;
  const openBox = (keyTarget?: Element | null) => {
    if (!runs) return;
    armKeyTarget(keyTarget);
    changeBox((held) =>
      failedInstructions === undefined
        ? { ...held, open: true, selectAll: false }
        : { ...held, open: true, selectAll: true, text: failedInstructions }
    );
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
      onRetry: isOpen ? (failedInstructions === undefined ? () => send() : () => openBox()) : undefined,
      onToggle: toggleOriginal,
      rewrite: shownRewrite,
      running: rewritePending,
      showingOriginal: original !== undefined,
      toggleKey: "w",
    },
    draft,
    // The box stays while a run holds the ask, which it says, and sends nothing until that run ends:
    // it opens only where a press runs, or again for the instructions a press found a run holding.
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
    running: rewriteRunning,
    start: (keyTarget) => send(undefined, keyTarget),
    startWithInstructions: openBox,
    toggleOriginal: shownRewrite?.state === "rewritten" ? toggleOriginal : undefined,
  };
}
