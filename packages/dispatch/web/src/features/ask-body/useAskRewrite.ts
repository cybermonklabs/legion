import { useQueryClient } from "@tanstack/react-query";
import { type ComponentProps, useLayoutEffect, useState } from "react";

import type { WriteBounds } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import type { Ask, AskRewriteAnswer, TextRewrite, TextWording } from "../../api/types";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { newerRewrite, originalWording } from "../inbox/ask-rewrite";
import type { AskPress } from "../inbox/ask-writes";
import { invalidateOwnerReads } from "../inbox/owner-reads";
import type { RewriteBadge } from "../inbox/RewriteBadge";
import { useKeyedWrite } from "../writes/useKeyedWrite";

/** One press of Rewrite: the ask it rewrites (`AskPress`), and its question as the write's label
 *  names it (`AskAnswerForm.questionLabel`). */
interface RewritePress extends AskPress {
  readonly questionWords: string;
}

/** The ask body's Rewrite, as `useAskRewrite` answers it. */
export interface AskRewrite {
  /** What the rewrite's badge draws (`RewriteBadge`), and what a press of it does. */
  readonly badge: ComponentProps<typeof RewriteBadge>;
  /** The question so far while the model writes the rewrite, drawn in place of the question
   *  until the rewrite applies: none before its first words, once the run ended, and where the
   *  draft's stream went before its end. */
  readonly draft: string | undefined;
  /** The wording the agent wrote, while the reader shows it in place of the rewrite
   *  (`originalWording`). */
  readonly original: TextWording | undefined;
  /** Whether a rewrite runs: the reader's press is out, or the ask's read says one runs. */
  readonly running: boolean;
  /** The reader's Rewrite, which the card's menu and its `r` press. It sends nothing for an ask
   *  that is not open, for an approval request, and while a rewrite runs. */
  readonly start: () => void;
  /** Shows the wording the agent wrote in place of the rewrite, or hides it (the card's `w`):
   *  present while the card shows a rewrite in place. */
  readonly toggleOriginal: (() => void) | undefined;
}

/**
 * The ask body's Rewrite of the ask it draws (`ask`, the form's `displayedAsk`): the write, the
 * rewrite the body shows, which wording it shows, and the badge that says how the rewrite stands.
 *
 * The route answers at once with the rewrite running, and the body then follows the ask's own
 * read, which the rewrite's quiet events (`ask.rewriting`, `ask.edited`, `ask.rewrite_failed`)
 * refresh on the live socket. The badge says how a refused press went, so the write is inline.
 * Each press carries the ask it rewrites (`AskPress`), as an answer's does (`useAskAnswerForm`):
 * what its landing reads again is that ask's, whichever ask a host draws the body for by then.
 */
export function useAskRewrite({
  ask,
  inBlock,
  isApproval,
  questionLabel,
  rewrite,
  root,
}: {
  ask: Ask;
  /** The body sits inside its decision block (`AskFrame`). */
  inBlock: boolean;
  isApproval: boolean;
  questionLabel: () => string;
  /** Rewrite's write (`AskBodyProps.rewrite`). */
  rewrite: (id: string, bounds: WriteBounds) => Promise<AskRewriteAnswer>;
  /** The body's root, whose decision block's frame is marked while the agent's wording stands in
   *  place of the block's text. */
  root: Element | null;
}): AskRewrite {
  const queryClient = useQueryClient();
  const [showingOriginal, setShowingOriginal] = useState(false);
  // The reader's newest press, and the ask it rewrites: the page's measure of what that press
  // drew (`useModelAidMark`).
  const [press, setPress] = useState<(ModelAidPress & { readonly askId: string }) | undefined>();
  // What a run's end changes: the ask's thread, and the reads of whatever owns it.
  const readAgain = (rewritten: Ask) => {
    invalidateOwnerReads(queryClient, rewritten);
    void queryClient.invalidateQueries({ queryKey: ["ask-thread", rewritten.id] });
  };
  const rewriting = useKeyedWrite({
    inline: true,
    label: (press: RewritePress) => `Rewrite of “${press.questionWords}”`,
    method: "POST",
    write: (press: RewritePress, bounds) => rewrite(press.ask.id, bounds),
    onSettled: (_answer, _error, press) => readAgain(press.ask),
  });
  // The press's state is the body's only while the press is of the ask on screen: a host draws
  // one card for one ask after another, and a rewrite of the ask drawn before is that ask's.
  const rewriteOfShown = rewriting.variables?.ask.id === ask.id;
  const rewritePending = rewriteOfShown && rewriting.isPending;
  // The rewrite the body shows: the newer of what the press landed with - Dispatch's answer, or a
  // failed press at the instant it was sent - and what the ask's read carries, since the read is
  // refreshed behind the answer or by a live event.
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
  // The draft is read once Dispatch holds the run, the press landed or the read says one runs: a
  // read sent before the run's commit finds no run, and its stream ends at once. The stream's end
  // reads the ask again: a run whose process stopped sends no event, and the read says how it
  // ended (`ask.rewrite`), so its last draft does not stay on the card in place of the question.
  const draftPath =
    shownRewrite?.state === "rewriting" ? `/api/v1/asks/${ask.id}/rewrites/stream` : null;
  const draft =
    useModelDraft<{ readonly body: string } | null>(draftPath, () => readAgain(ask))?.body ||
    undefined;
  // In a decision block the card's own wording, the agent's or the model's draft, stands in place
  // of the document's text: the block's frame is marked while it does, and its content hole hides
  // (`styles.css`). The mark is on the frame, outside the editor's content, so the editor reads
  // nothing of it.
  const ownWordsInBlock = inBlock && (original !== undefined || draft !== undefined);
  useLayoutEffect(() => {
    const frameElement = root?.closest('[data-proof-block-type="ask"]');
    if (!ownWordsInBlock || frameElement == null) return undefined;
    frameElement.setAttribute("data-ask-original", "");
    return () => frameElement.removeAttribute("data-ask-original");
  }, [root, ownWordsInBlock]);
  const isOpen = ask.state === "open";
  const startRewrite = () => {
    if (!isOpen || isApproval || rewriteRunning) return;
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
