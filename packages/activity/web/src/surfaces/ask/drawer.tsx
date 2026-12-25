import {
  Button,
  Checkbox,
  Dialog,
  DialogClose,
  DialogDescription,
  DialogPopup,
  DialogTitle,
  Field,
  Textarea,
} from "@legion/design/ui";
import {
  type FormEvent,
  memo,
  useCallback,
  useEffect,
  useEffectEvent,
  useRef,
  useState,
} from "react";
import { type AskInput, type AskJob, askInputSchema } from "../../../../shared/ask";
import { type Selection, selectionParams } from "../../../../shared/contract";
import { ActivityReadError } from "../../api";
import { Answer, AskSelection, duration } from "./answer";
import { AskNoResponseError, cancelAsk, isBusy, readAsk, startAsk } from "./api";

export type AskRequest = { selection: Selection; question?: string };

type Mode = NonNullable<AskInput["mode"]>;
type Turn = {
  question: string;
  mode: Mode;
  job?: AskJob;
  expired?: boolean;
  restarted?: boolean;
  requestError?: string;
  /** The service was busy, so the question did not start; the person can send it again. */
  busy?: boolean;
  /** The service was busy while the drawer checked this question; it checks again. */
  checkAgain?: number;
  unconfirmed?: boolean;
  pollError?: string;
  unavailable?: boolean;
  cancelError?: string;
  cancelling?: boolean;
};
type Thread = { draft: string; mode: Mode; turns: Turn[] };

const EMPTY_THREAD: Thread = { draft: "", mode: "scoped", turns: [] };
const STARTERS = [
  "How many issues are in scope?",
  "Which sessions are linked to issues in scope?",
  "Which pull requests merged in this window?",
];

function unanswered(turn: Turn) {
  return (
    turn.requestError !== undefined ||
    turn.busy === true ||
    turn.unavailable === true ||
    turn.job?.status === "failed" ||
    turn.job?.status === "cancelled"
  );
}

function updateLast(thread: Thread, patch: Partial<Turn>): Thread {
  const last = thread.turns.at(-1);
  if (!last) return thread;
  const next = { ...last, ...patch };
  const draft =
    !thread.draft && unanswered(next) && !unanswered(last) ? next.question : thread.draft;
  return { ...thread, draft, turns: [...thread.turns.slice(0, -1), next] };
}

function startOver(thread: Thread): Thread {
  const turns = thread.turns.map((turn) =>
    turn.job?.status === "complete" ? { ...turn, expired: true } : turn
  );
  return updateLast({ ...thread, turns }, { restarted: true });
}

function isRunning(job: AskJob) {
  return job.status === "planning" || job.status === "reading";
}

function failure(error: unknown, message: string) {
  return error instanceof Error ? error.message : message;
}

function statusText(turn: Turn) {
  if (turn.cancelling) return "Cancelling…";
  if (turn.busy) return "Activity is busy, so this question did not start.";
  if (turn.requestError)
    return turn.unconfirmed
      ? "Could not confirm submission."
      : "Ask could not start this question.";
  if (turn.pollError) return "Progress unavailable.";
  if (turn.checkAgain !== undefined && turn.job && isRunning(turn.job))
    return "Activity is busy; checking this question again…";
  switch (turn.job?.status) {
    case undefined:
      return "Submitting question…";
    case "planning":
      return "Planning the query…";
    case "reading":
      return "Reading sources…";
    case "complete":
      return `Answer ready in ${duration(turn.job.elapsedMs)}.`;
    case "failed":
      return "Ask could not answer this question.";
    case "cancelled":
      return "Question cancelled.";
  }
}

const TurnEntry = memo(function TurnEntry({
  turn,
  working,
  followUp,
  onRetry,
}: {
  turn: Turn;
  working: boolean;
  followUp: (question: string, previous: string) => void;
  onRetry?: () => void;
}) {
  const { job } = turn;
  const error =
    turn.requestError ??
    (job?.status === "failed" ? job.error.message : undefined) ??
    turn.cancelError ??
    turn.pollError;
  return (
    <li className="space-y-2">
      <div className="rounded-lg bg-bg p-3">
        <p className="text-xs text-text-muted">
          Your question{turn.mode === "exploratory" && " · Explore with SQL"}
        </p>
        <p className="text-sm font-medium wrap-anywhere whitespace-pre-wrap">{turn.question}</p>
      </div>
      {turn.restarted && (
        <p className="text-xs text-text-muted">
          The earlier answer expired, so this question starts a new conversation.
        </p>
      )}
      {job?.status === "complete" ? (
        <>
          <Answer answer={job.answer} elapsedMs={job.elapsedMs} />
          {!turn.expired &&
            job.answer.followUps?.map((question) => (
              <Button
                key={question}
                variant="secondary-compact"
                refused={working ? "Wait for the current question or cancel it." : undefined}
                onClick={() => followUp(question, job.id)}
              >
                {question}
              </Button>
            ))}
        </>
      ) : (
        <>
          <p className="flex flex-wrap items-center gap-2 text-sm text-text-muted">
            {statusText(turn)}
            {job && <span className="text-xs">{duration(job.elapsedMs)}</span>}
          </p>
          {error && (
            <p role="alert" className="text-sm text-danger wrap-anywhere">
              {error}
            </p>
          )}
          {turn.busy && onRetry && (
            <Button type="button" onClick={onRetry}>
              Try again
            </Button>
          )}
        </>
      )}
    </li>
  );
});

export function AskDrawer({
  request,
  open,
  onOpenChange,
}: {
  request: AskRequest;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const [threads, setThreads] = useState(() => new Map<string, Thread>());
  const composer = useRef<HTMLTextAreaElement>(null);
  const close = useRef<HTMLButtonElement>(null);
  const send = useRef<HTMLButtonElement>(null);
  const cancelButton = useRef<HTMLButtonElement>(null);
  const conversation = useRef<HTMLDivElement>(null);
  const turns = useRef<HTMLOListElement>(null);
  const { selection } = request;
  const key = selectionParams(selection).toString();
  const thread = threads.get(key) ?? EMPTY_THREAD;
  const last = thread.turns.at(-1);
  const job = last?.job;
  const working =
    last !== undefined &&
    !last.unavailable &&
    (job ? isRunning(job) : !last.requestError && !last.busy);
  const polling = working && job !== undefined && !last?.pollError && !last?.cancelling;
  const previous = thread.turns.findLast(
    (turn) => turn.job?.status === "complete" && !turn.expired
  )?.job;

  const update = useCallback((threadKey: string, change: (thread: Thread) => Thread) => {
    setThreads((current) =>
      new Map(current).set(threadKey, change(current.get(threadKey) ?? EMPTY_THREAD))
    );
  }, []);

  const replaceThread = useEffectEvent((question: string) => {
    const running = thread.turns.at(-1)?.job;
    // The conversation is gone after this, so a failed cancel has nowhere to show;
    // the server's deadline still ends the question.
    if (running && isRunning(running)) cancelAsk(running.id).catch(() => undefined);
    update(key, () => ({ ...EMPTY_THREAD, draft: question }));
  });

  useEffect(() => {
    if (request.question) replaceThread(request.question);
  }, [request]);

  useEffect(() => {
    if (!job || !polling) return;
    const controller = new AbortController();
    // A verified answer often arrives in well under a second; later reads back off.
    const timer = setTimeout(
      async () => {
        try {
          const next = await readAsk(job.id, controller.signal);
          if (!controller.signal.aborted) {
            if (!isRunning(next) && document.activeElement === cancelButton.current) {
              send.current?.focus();
            }
            update(key, (current) =>
              current.turns.at(-1)?.cancelling ? current : updateLast(current, { job: next })
            );
          }
        } catch (error) {
          if (!controller.signal.aborted && isBusy(error)) {
            // The question keeps running on the server; check it again after the shared retries.
            update(key, (current) =>
              current.turns.at(-1)?.cancelling
                ? current
                : updateLast(current, { checkAgain: Date.now() })
            );
          } else if (!controller.signal.aborted) {
            const unavailable =
              error instanceof ActivityReadError && error.code === "ask_not_found";
            if (unavailable && document.activeElement === cancelButton.current)
              send.current?.focus();
            update(key, (current) =>
              current.turns.at(-1)?.cancelling
                ? current
                : updateLast(current, {
                    unavailable,
                    pollError: failure(error, "Could not check this question."),
                  })
            );
          }
        }
      },
      job.elapsedMs < 2_000 ? 250 : 1_000
    );
    return () => {
      clearTimeout(timer);
      controller.abort();
    };
  }, [job, key, polling, update, last?.checkAgain]);

  const turnCount = thread.turns.length;
  const phase = job?.status;
  useEffect(() => {
    const node = conversation.current;
    const latest = turns.current?.lastElementChild;
    if (!open || !node || !latest) return;
    node.scrollTop += latest.getBoundingClientRect().top - node.getBoundingClientRect().top - 8;
  }, [key, open, turnCount, phase]);

  const { scope } = selection;
  const starters =
    scope.kind === "experiments"
      ? ["How many sessions are there?", "Which sessions recorded activity?"]
      : scope.kind === "roots" && scope.roots.length === 1
        ? [`What happened on ${scope.roots[0]}?`, ...STARTERS]
        : STARTERS;
  const question = thread.draft.trim();
  const input = askInputSchema.safeParse({
    question,
    mode: thread.mode,
    previous: previous?.id,
  });
  const inputIssue = input.success || !question ? undefined : "Use 4,000 characters or fewer.";

  const start = useCallback(
    async (data: AskInput) => {
      try {
        const next = await startAsk(selection, data).catch((error: unknown) => {
          // The server keeps a finished question for a limited time and loses it on a restart.
          const forgotten = error instanceof ActivityReadError && error.code === "ask_not_found";
          if (!forgotten || !data.previous) throw error;
          update(key, startOver);
          return startAsk(selection, { ...data, previous: undefined });
        });
        update(key, (current) => updateLast(current, { job: next }));
      } catch (error) {
        update(key, (current) =>
          updateLast(
            current,
            isBusy(error)
              ? { busy: true }
              : {
                  requestError: failure(error, "Could not submit the question."),
                  unconfirmed: error instanceof AskNoResponseError,
                }
          )
        );
      }
    },
    [key, selection, update]
  );

  const sendQuestion = useCallback(
    async (question: AskInput, clearDraft: boolean) => {
      if (working) return;
      const turn: Turn = { question: question.question, mode: question.mode ?? "scoped" };
      update(key, (current) => ({
        ...current,
        draft: clearDraft ? "" : current.draft,
        turns: [...current.turns, turn],
      }));
      await start(question);
    },
    [key, start, update, working]
  );

  const followUp = useCallback(
    (question: string, previous: string) => {
      void sendQuestion({ question, previous, mode: thread.mode }, false);
    },
    [sendQuestion, thread.mode]
  );

  function submit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (input.success) void sendQuestion(input.data, true);
  }

  async function retry() {
    if (!last?.busy) return;
    const data = askInputSchema.parse({
      question: last.question,
      mode: last.mode,
      previous: previous?.id,
    });
    update(key, (current) => ({ ...updateLast(current, { busy: false }), draft: "" }));
    await start(data);
  }

  async function cancel() {
    if (!job || !isRunning(job) || last?.cancelling) return;
    update(key, (current) =>
      updateLast(current, { cancelling: true, cancelError: undefined, pollError: undefined })
    );
    try {
      const next = await cancelAsk(job.id);
      if (!isRunning(next) && document.activeElement === cancelButton.current)
        send.current?.focus();
      update(key, (current) => updateLast(current, { job: next, cancelling: false }));
    } catch (error) {
      const unavailable = error instanceof ActivityReadError && error.code === "ask_not_found";
      if (unavailable && document.activeElement === cancelButton.current) send.current?.focus();
      update(key, (current) =>
        updateLast(current, {
          cancelling: false,
          unavailable,
          cancelError: failure(error, "Could not cancel the question."),
        })
      );
    }
  }

  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogPopup
        placement="right"
        initialFocus={close}
        className="activity-ask-drawer grid grid-rows-[auto_minmax(0,1fr)_auto] overflow-hidden! p-0! sm:max-w-xl!"
      >
        <header className="space-y-2 border-b border-border px-4 py-3 sm:px-5">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <DialogTitle>Ask Activity</DialogTitle>
            <div className="flex items-center gap-2">
              {thread.turns.length > 0 && (
                <Button
                  variant="ghost"
                  refused={working ? "Wait for the question or cancel it." : undefined}
                  onClick={() => {
                    update(key, () => EMPTY_THREAD);
                    close.current?.focus();
                  }}
                >
                  New conversation
                </Button>
              )}
              <DialogClose ref={close}>Close</DialogClose>
            </div>
          </div>
          <DialogDescription>Ask a question about the selected activity.</DialogDescription>
          <AskSelection selection={selection} />
        </header>

        <div
          ref={conversation}
          className="min-w-0 overflow-y-auto overscroll-contain px-4 py-4 sm:px-5"
        >
          {thread.turns.length === 0 ? (
            <section aria-label="Starter questions" className="space-y-3">
              <h2 className="text-sm font-medium">Try a question</h2>
              <ul className="space-y-2">
                {starters.map((starter) => (
                  <li key={starter}>
                    <button
                      type="button"
                      className="min-h-11 rounded-md border border-border-strong px-3 py-2 text-left text-sm font-medium hover:bg-surface-hover"
                      onClick={() => {
                        update(key, (current) => ({ ...current, draft: starter }));
                        composer.current?.focus();
                      }}
                    >
                      {starter}
                    </button>
                  </li>
                ))}
              </ul>
            </section>
          ) : (
            <ol ref={turns} aria-label="Conversation" className="space-y-4">
              {thread.turns.map((turn, index) => (
                <TurnEntry
                  key={index}
                  turn={turn}
                  working={working}
                  followUp={followUp}
                  onRetry={index === thread.turns.length - 1 ? retry : undefined}
                />
              ))}
            </ol>
          )}
        </div>

        <form className="space-y-2 border-t border-border px-4 py-3 sm:px-5" onSubmit={submit}>
          <p role="status" className="sr-only">
            {last ? statusText(last) : ""}
          </p>
          <Field label={previous ? "Follow-up question" : "Question"} error={inputIssue}>
            <Textarea
              ref={composer}
              rows={2}
              value={thread.draft}
              onChange={(event) => {
                const draft = event.target.value;
                update(key, (current) => ({ ...current, draft }));
              }}
            />
          </Field>
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1">
            <Checkbox
              label="Explore with SQL"
              checked={thread.mode === "exploratory"}
              onCheckedChange={(checked) =>
                update(key, (current) => ({
                  ...current,
                  mode: checked ? "exploratory" : "scoped",
                }))
              }
            />
            <div className="flex flex-wrap items-center gap-2">
              {last?.pollError && working && (
                <Button
                  onClick={() => {
                    update(key, (current) => updateLast(current, { pollError: undefined }));
                    cancelButton.current?.focus();
                  }}
                >
                  Check progress
                </Button>
              )}
              {job && working && (
                <Button ref={cancelButton} pending={last?.cancelling} onClick={() => void cancel()}>
                  Cancel question
                </Button>
              )}
              <Button
                ref={send}
                type="submit"
                variant="primary"
                pending={working}
                refused={!question ? "Enter a question." : inputIssue}
              >
                {previous ? "Send follow-up" : "Ask"}
              </Button>
            </div>
          </div>
          {thread.mode === "exploratory" && (
            <p className="border-l-2 border-attention pl-2 text-xs text-text-muted">
              A model writes SQL over the selected rows. Check the query and rows before you rely on
              the answer.
            </p>
          )}
        </form>
      </DialogPopup>
    </Dialog>
  );
}
