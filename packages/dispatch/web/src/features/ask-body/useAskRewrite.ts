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
import { askRewriteWrite, returnedInstructionsKey } from "./ask-rewrite-write";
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
  const heldBox = box.askId === ask.id ? box : closedBox(ask.id);
  const changeBox = (change: (held: HeldBox) => HeldBox) =>
    setBox((held) => change(held.askId === ask.id ? held : closedBox(ask.id)));
  const rewriting = useKeyedWrite({
    detail: (press: RewritePress) => press.instructions ?? null,
    inline: true,
    kind: askRewriteWrite,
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
  const returned = useQuery<string | null>({
    enabled: false,
    queryFn: () => null,
    queryKey: returnedInstructionsKey(ask.id),
  }).data;
  const boxIsEmpty = heldBox.text === "";
  useLayoutEffect(() => {
    if (returned == null || !boxIsEmpty) return;
    queryClient.setQueryData(returnedInstructionsKey(ask.id), null);
    setBox({ askId: ask.id, open: true, selectAll: false, text: returned });
  }, [ask.id, boxIsEmpty, queryClient, returned]);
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
  const draftPath =
    shownRewrite?.state === "rewriting" &&
    typeof startedRun === "string" &&
    compareTimestamps(shownRewrite.at, startedRun) === 0
      ? `/api/v2/asks/${ask.id}/rewrites/stream`
      : null;
  const streamed =
    useModelDraft<{ readonly body: string } | null>(
      draftPath,
      () => readAgain(ask),
      shownRewrite?.at
    )?.body || undefined;
  const failed = shownRewrite?.state === "failed";
  const settled =
    (shownRewrite?.state === "rewritten" && !showingOriginal) || failed ? ask.question : undefined;
  const reveal = useDraftReveal(streamed, settled, !inBlock);
  const draft = reveal.markdown;
  const ownWordsInBlock = inBlock && (original !== undefined || draft !== undefined);
  useLayoutEffect(() => {
    const frameElement = root?.closest('[data-proof-block-type="ask"]');
    if (!ownWordsInBlock || frameElement == null) return undefined;
    frameElement.setAttribute("data-ask-original", "");
    return () => frameElement.removeAttribute("data-ask-original");
  }, [root, ownWordsInBlock]);
  const isOpen = ask.state === "open";
  const runs = isOpen && !isApproval && !rewriteRunning;
  const armKeyTarget = (keyTarget: Element | null | undefined, arm: (control: Element) => void) => {
    if (
      keyTarget != null &&
      (root?.closest("[data-ask-card]") ?? root)?.contains(keyTarget) === true
    ) {
      arm(keyTarget);
    }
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
  const toggleOriginal = () => setShowingOriginal((shown) => !shown);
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
