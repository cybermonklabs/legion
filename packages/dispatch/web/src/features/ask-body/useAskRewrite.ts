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

/** One press of Rewrite: the ask it rewrites (`AskPress`), and its question as the write's label
 *  names it (`AskAnswerForm.questionLabel`). */
interface RewritePress extends AskPress {
  readonly questionWords: string;
}

/** The ask body's Rewrite, as `useAskRewrite` answers it. */
export interface AskRewrite {
  /** What the rewrite's badge draws (`RewriteBadge`), and what a press of it does. */
  readonly badge: ComponentProps<typeof RewriteBadge>;
  /** The question so far while the model writes the rewrite the reader's own press started,
   *  drawn in place of the question until the rewrite applies: none before its first words, none
   *  once the draft's stream goes before its end, and none once the read its end frame makes has
   *  landed. */
  readonly draft: string | undefined;
  /** The wording the agent wrote, while the reader shows it in place of the rewrite
   *  (`originalWording`). */
  readonly original: TextWording | undefined;
  /** Whether a rewrite runs: the reader's press is out, or the ask's read says one runs. */
  readonly running: boolean;
  /** The reader's Rewrite, which the card's menu and its `r` press. It sends nothing for an ask
   *  that is not open, for an approval request, and while a rewrite runs. `r` passes the control
   *  it acted from (`keyTarget`); the menu's item and the badge's own press pass none. */
  readonly start: (keyTarget?: Element | null) => void;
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
  // What a run's end changes: the ask's thread, and the reads of whatever owns it. It settles once
  // each read has landed and the page has been told of it, in the notify manager's flush after the
  // reads' own, so what waits on it sees the page drawn from what the reads say.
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
  // Dispatch sends a run's draft to the person whose press started it alone, so the body reads
  // the draft stream only for the run its own press started, while the rewrite it shows is that
  // run: a run a read shows on a page drawn while it runs, another person's, or one a press found
  // already running (`started: false`) opens no stream, which would send nothing but its end. The
  // draft is read once Dispatch holds the run, as the press landed: a read sent before the run's
  // commit finds no run, and its stream ends at once. The stream's end frame reads the ask again,
  // since a run whose process stopped sends no event, and the draft stays until that read has
  // landed: a read that says how the run ended has turned the path null by then, so the card goes
  // from the last draft to the rewrite with nothing between, and one that still says the run goes
  // on drops the draft then.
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
