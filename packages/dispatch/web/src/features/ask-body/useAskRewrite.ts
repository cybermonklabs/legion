import { notifyManager, useQueryClient } from "@tanstack/react-query";
import { type ComponentProps, useLayoutEffect, useState } from "react";

import type { WriteBounds } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import type { Ask, AskRewriteAnswer, TextRewrite, TextWording } from "../../api/types";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { compareTimestamps } from "../../lib/timestamps";
import { newerRewrite, originalWording } from "../inbox/ask-rewrite";
import type { AskPress } from "../inbox/ask-writes";
import { ownerReadKeys } from "../inbox/owner-reads";
import type { RewriteBadge } from "../inbox/RewriteBadge";
import { useKeyedWrite } from "../writes/useKeyedWrite";

/** One press of Rewrite: the ask it rewrites (`AskPress`), its question as the write's label
 *  names it (`AskAnswerForm.questionLabel`), and the person's instructions, where they gave
 *  some. */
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

/** The ask body's Rewrite, as `useAskRewrite` answers it. */
export interface AskRewrite {
  /** What the rewrite's badge draws (`RewriteBadge`), and what a press of it does. */
  readonly badge: ComponentProps<typeof RewriteBadge>;
  /** The question so far while the model writes the rewrite the reader's own press started,
   *  drawn in place of the question until the rewrite applies: none before its first words, none
   *  once the draft's stream goes before its end, and none once the read its end frame makes has
   *  landed. */
  readonly draft: string | undefined;
  /** The instructions box while it is open, else undefined. */
  readonly instructions: RewriteInstructions | undefined;
  /** The wording the agent wrote, while the reader shows it in place of the rewrite
   *  (`originalWording`). */
  readonly original: TextWording | undefined;
  /** Whether a rewrite runs: the reader's press is out, or the ask's read says one runs. */
  readonly running: boolean;
  /** The reader's Rewrite, which the card's menu and its `r` press: it sends no instructions. It
   *  sends nothing for an ask that is not open, for an approval request, and while a rewrite
   *  runs. */
  readonly start: () => void;
  /** Opens the instructions box (the card's menu and its `Shift+R`), holding what it held when it
   *  last closed, or the failed run's instructions, selected. It opens nothing where `start`
   *  sends nothing. */
  readonly startWithInstructions: () => void;
  /** Shows the wording the agent wrote in place of the rewrite, or hides it (the card's `w`):
   *  present while the card shows a rewrite in place. */
  readonly toggleOriginal: (() => void) | undefined;
}

/**
 * The ask body's Rewrite of the ask it draws (`ask`, the form's `displayedAsk`): the write, the
 * rewrite the body shows, which wording it shows, the badge that says how the rewrite stands, and
 * the box a person's instructions are typed in.
 *
 * The route answers at once with the rewrite running, and the body then follows the ask's own
 * read, which the rewrite's quiet events (`ask.rewriting`, `ask.edited`, `ask.rewrite_failed`)
 * refresh on the live socket. The badge says how a refused press went, so the write is inline.
 * Each press carries the ask it rewrites (`AskPress`), as an answer's does (`useAskAnswerForm`):
 * what its landing reads again is that ask's, whichever ask a host draws the body for by then.
 *
 * The box closes on a send; Escape, or the focus leaving it, closes it and keeps its text for the
 * next opening while the card draws the same ask. A run of instructions that failed offers them
 * back: its badge, and `Shift+R`, open the box with them selected, and its tooltip ends with the
 * words that say so in place of Try again.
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
  rewrite: (id: string, bounds: WriteBounds, instructions?: string) => Promise<AskRewriteAnswer>;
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
  // The press's state is the body's only while the press is of the ask on screen: a host draws
  // one card for one ask after another, and a rewrite of the ask drawn before is that ask's.
  const rewriteOfShown = rewriting.variables?.ask.id === ask.id;
  const rewritePending = rewriteOfShown && rewriting.isPending;
  // The rewrite the body shows: the newer of what the press landed with - Dispatch's answer, or a
  // failed press at the instant it was sent, with the instructions it sent - and what the ask's
  // read carries, since the read is refreshed behind the answer or by a live event.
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
  const runs = isOpen && !isApproval && !rewriteRunning;
  const send = (instructions?: string) => {
    if (!runs) return;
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
  const openBox = () => {
    if (!runs) return;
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
      onRetry: isOpen ? (failedInstructions === undefined ? () => send() : openBox) : undefined,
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
    start: () => send(),
    startWithInstructions: openBox,
    toggleOriginal: shownRewrite?.state === "rewritten" ? toggleOriginal : undefined,
  };
}
