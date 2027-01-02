import type { Ask, TextRewrite, TextWording } from "@legion/contracts";
import type { AskRewriteAnswer } from "@legion/contracts/dispatch-api-v2";
import { notifyManager, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ComponentProps, useState } from "react";
import { api, type WriteBounds } from "../../api/client";
import { useModelDraft } from "../../api/model-draft";
import { sameRead } from "../../api/read-purpose";
import { armAcceptedPress, armHeldControl } from "../../components/focus-place";
import { type ModelAidPress, useModelAidMark } from "../../lib/model-aid-mark";
import { compareTimestamps } from "../../lib/timestamps";
import { newerRewrite, originalWording } from "../inbox/ask-rewrite";
import type { AskPress } from "../inbox/ask-writes";
import { blockQuestionKey } from "../inbox/block-question";
import { nameAskRow, ownerReadKeys } from "../inbox/owner-reads";
import type { RewriteBadge } from "../inbox/RewriteBadge";
import { doubtedNote } from "../writes/keyed-write";
import { useCardReadHold } from "../writes/read-hold";
import { useKeyedWrite } from "../writes/useKeyedWrite";
import { askRewriteWrite } from "./ask-rewrite-write";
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

async function runGoesOn(askId: string, run: string): Promise<boolean> {
  const { ask } = await api.getAsk(askId);
  return (
    ask.state === "open" &&
    ask.rewrite?.state === "rewriting" &&
    compareTimestamps(ask.rewrite.at, run) === 0
  );
}

export interface AskRewrite {
  readonly badge: ComponentProps<typeof RewriteBadge>;
  readonly draft: string | undefined;
  readonly blockDraft: string | null | undefined;
  readonly instructions: RewriteInstructions | undefined;
  readonly original: TextWording | undefined;
  readonly runAt: string | undefined;
  readonly revealing: boolean;
  readonly running: boolean;
  readonly shownRewrite: TextRewrite | undefined;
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
  const readHeld = useCardReadHold();
  const [showingOriginal, setShowingOriginal] = useState(false);
  const [press, setPress] = useState<(ModelAidPress & { readonly askId: string }) | undefined>();
  const readAgain = (rewritten: Ask): Promise<void> => {
    nameAskRow(queryClient, rewritten);
    return Promise.all(
      [
        ...ownerReadKeys(rewritten),
        ["ask-thread", rewritten.id],
        blockQuestionKey(rewritten.block_artifact?.id),
      ].map((queryKey) => queryClient.invalidateQueries({ queryKey }))
    ).then(() => {
      const { promise, resolve } = Promise.withResolvers<void>();
      notifyManager.schedule(resolve);
      return promise;
    });
  };
  const [box, setBox] = useState<HeldBox>(() => closedBox(ask.id));
  const heldBox = box.askId === ask.id ? box : closedBox(ask.id);
  const changeBox = (change: (held: HeldBox) => HeldBox) =>
    setBox((held) => change(held.askId === ask.id ? held : closedBox(ask.id)));
  const rewriting = useKeyedWrite({
    detail: (press: RewritePress) => press.instructions ?? null,
    inline: true,
    kind: askRewriteWrite,
    label: (press: RewritePress) => `Rewrite of “${press.questionWords}”`,
    method: "PUT",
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
          reason:
            doubtedNote(
              rewriting.error,
              "the rewrite",
              "made",
              "The question is read again from Dispatch."
            ) ?? rewriting.error.message,
          state: "failed",
        }
      : (rewriting.data?.rewrite ?? undefined);
  const editedAfterPress =
    pressRewrite?.state === "rewriting" &&
    ask.rewrite === undefined &&
    ask.edited_at != null &&
    compareTimestamps(ask.edited_at, pressRewrite.at) > 0;
  const shownRewrite = newerRewrite(editedAfterPress ? undefined : pressRewrite, ask.rewrite);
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
    (!inBlock || !rewritePending) &&
    shownRewrite?.state === "rewriting" &&
    typeof startedRun === "string" &&
    compareTimestamps(shownRewrite.at, startedRun) === 0
      ? `/api/v2/asks/${ask.id}/rewrite?at=${encodeURIComponent(startedRun)}`
      : null;
  const run = typeof startedRun === "string" ? startedRun : undefined;
  const streamed = useModelDraft<{ readonly body: string } | null>(
    draftPath,
    async (last) => {
      const asBefore = sameRead();
      if (!last && run !== undefined && (await runGoesOn(ask.id, run))) return;
      await asBefore(() => readAgain(ask));
    },
    run
  );
  const failed = shownRewrite?.state === "failed";
  const settled =
    (shownRewrite?.state === "rewritten" && !showingOriginal) || failed ? ask.question : undefined;
  const reveal = useDraftReveal(streamed?.body || undefined, settled, !inBlock);
  const draft = reveal.markdown;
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
    if (!runs || readHeld()) return;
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
    blockDraft: streamed === null ? null : streamed?.body,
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
    runAt: !rewritePending && shownRewrite?.state === "rewriting" ? shownRewrite.at : undefined,
    revealing: reveal.revealing,
    running: rewriteRunning,
    shownRewrite,
    start: (keyTarget) => send(undefined, keyTarget),
    startWithInstructions: openBox,
    toggleOriginal: shownRewrite?.state === "rewritten" ? toggleOriginal : undefined,
  };
}
